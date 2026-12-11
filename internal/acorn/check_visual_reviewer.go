package acorn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// VisualSeverityBlocking marks a finding that fails the visual-reviewer gate.
	VisualSeverityBlocking = "BLOCKING"
	// VisualSeverityAdvisory marks an informational visual finding that does not block landing.
	VisualSeverityAdvisory = "ADVISORY"

	visualPreviewReadyTimeout = 10 * time.Second
	visualPlaywrightTimeout   = 60 * time.Second
)

var (
	cssOutlineNoneRe  = regexp.MustCompile(`(?i)\boutline\s*:\s*(?:none|0(?:px|em|rem)?)\b`)
	cssFocusVisibleRe = regexp.MustCompile(`(?i):focus-visible\b`)
)

// VisualReviewerCheckOptions configures CheckVisualReviewer execution and test injection.
type VisualReviewerCheckOptions struct {
	PreviewURL       string
	PreviewCommand   string
	OutDir           string
	SkipPlaywright   bool
	Getenv           func(string) string
	LookPath         func(string) (string, error)
	PlaywrightRunner func(ctx context.Context, req PlaywrightRunRequest) (PlaywrightRunResult, error)
}

// VisualReviewerFinding represents a single static or browser-based visual finding.
type VisualReviewerFinding struct {
	Severity string `json:"severity"` // "BLOCKING" | "ADVISORY"
	File     string `json:"file"`
	Line     int    `json:"line"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
	Viewport string `json:"viewport,omitempty"`
}

// VisualReviewerCheckReport summarises the outcome of CheckVisualReviewer.
type VisualReviewerCheckReport struct {
	Passed            bool                    `json:"passed"`
	FilesChecked      int                     `json:"files_checked"`
	Findings          []VisualReviewerFinding `json:"findings,omitempty"`
	Artifacts         []string                `json:"artifacts,omitempty"`
	PlaywrightSkipped bool                    `json:"playwright_skipped,omitempty"`
	SkipReason        string                  `json:"skip_reason,omitempty"`
}

// PlaywrightRunRequest describes a headless Playwright verification run.
type PlaywrightRunRequest struct {
	URL     string
	Workdir string
	OutDir  string
}

// PlaywrightRunResult holds the structured output from a headless Playwright run.
type PlaywrightRunResult struct {
	Findings   []VisualReviewerFinding `json:"findings,omitempty"`
	Artifacts  []string                `json:"artifacts,omitempty"`
	Skipped    bool                    `json:"skipped,omitempty"`
	SkipReason string                  `json:"skip_reason,omitempty"`
}

// CheckVisualReviewer runs deterministic static UI checks across HTML/CSS files
// in workdir, and optionally launches a headless Playwright verification pass
// across desktop (1440x900) and mobile (390x844) viewports when a preview URL,
// preview command, or static site/index.html is present.
func CheckVisualReviewer(workdir string, opts VisualReviewerCheckOptions) (VisualReviewerCheckReport, error) {
	trimmed := strings.TrimSpace(workdir)
	if trimmed == "" {
		trimmed = "."
	}
	absWorkdir, err := filepath.Abs(trimmed)
	if err != nil {
		return VisualReviewerCheckReport{}, fmt.Errorf("resolve workdir %q: %w", workdir, err)
	}
	canonWorkdir, err := filepath.EvalSymlinks(absWorkdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return VisualReviewerCheckReport{Passed: true}, nil
		}
		return VisualReviewerCheckReport{}, fmt.Errorf("canonicalise workdir %q: %w", absWorkdir, err)
	}

	report := VisualReviewerCheckReport{Passed: true}

	walkErr := filepath.WalkDir(absWorkdir, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, resErr := filepath.EvalSymlinks(path)
			if resErr != nil {
				return fmt.Errorf("resolve symlink %q: %w", path, resErr)
			}
			if !pathWithinRoot(resolved, canonWorkdir) {
				return fmt.Errorf("symlink %q escapes workdir %q", path, absWorkdir)
			}
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if path != absWorkdir && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "_site") {
				return filepath.SkipDir
			}
			return nil
		}

		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".html" && ext != ".htm" && ext != ".css" {
			return nil
		}
		report.FilesChecked++

		rel, relErr := filepath.Rel(absWorkdir, path)
		if relErr != nil {
			rel = path
		}
		relSlash := filepath.ToSlash(rel)

		switch ext {
		case ".html", ".htm":
			findings, checkErr := checkVisualHTMLFile(absWorkdir, canonWorkdir, path, relSlash)
			if checkErr != nil {
				return checkErr
			}
			report.Findings = append(report.Findings, findings...)
		case ".css":
			findings, checkErr := checkVisualCSSFile(path, relSlash)
			if checkErr != nil {
				return checkErr
			}
			report.Findings = append(report.Findings, findings...)
		}
		return nil
	})
	if walkErr != nil {
		return VisualReviewerCheckReport{}, walkErr
	}

	siteIndex := filepath.Join(canonWorkdir, "site", "index.html")
	_, siteErr := os.Stat(siteIndex)
	hasStaticSite := siteErr == nil
	wantsPlaywright := strings.TrimSpace(opts.PreviewURL) != "" || strings.TrimSpace(opts.PreviewCommand) != "" || hasStaticSite

	if opts.SkipPlaywright {
		if wantsPlaywright {
			report.PlaywrightSkipped = true
			report.SkipReason = "skipped via --skip-playwright"
		}
	} else if wantsPlaywright {
		pwRes, pwErr := runVisualPlaywrightPass(canonWorkdir, opts)
		if pwErr != nil {
			return VisualReviewerCheckReport{}, pwErr
		}
		report.PlaywrightSkipped = pwRes.Skipped
		report.SkipReason = pwRes.SkipReason
		report.Findings = append(report.Findings, pwRes.Findings...)
		report.Artifacts = append(report.Artifacts, pwRes.Artifacts...)
	}

	sortVisualFindings(report.Findings)
	sort.Strings(report.Artifacts)
	for _, f := range report.Findings {
		if strings.EqualFold(f.Severity, VisualSeverityBlocking) {
			report.Passed = false
			break
		}
	}
	return report, nil
}

func checkVisualHTMLFile(absWorkdir, canonWorkdir, path, relSlash string) ([]VisualReviewerFinding, error) {
	raw, err := readWebAgencyBounded(path, MaxWebAgencyFileBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relSlash, err)
	}
	if !utf8.Valid(raw) {
		return []VisualReviewerFinding{{
			Severity: VisualSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "utf8",
			Message:  "HTML file is not valid UTF-8",
		}}, nil
	}

	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	stripped := stripHTMLCommentsPreservingLines(content)
	tokens := scanHTMLTokens(stripped)

	var findings []VisualReviewerFinding
	var (
		hasViewportMeta bool
		hasBody         bool
		hasNav          bool
		hasSkipLink     bool
	)
	fileDir := filepath.Dir(path)

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.isEnd {
			continue
		}
		switch tok.name {
		case "meta":
			if nameVal, ok := tok.attr("name"); ok && strings.EqualFold(strings.TrimSpace(nameVal), "viewport") {
				if contentVal, ok := tok.attr("content"); ok && strings.TrimSpace(contentVal) != "" {
					hasViewportMeta = true
				}
			}
		case "body":
			hasBody = true
		case "nav":
			hasNav = true
		case "img":
			if _, ok := tok.attr("alt"); !ok {
				findings = append(findings, VisualReviewerFinding{
					Severity: VisualSeverityBlocking,
					File:     relSlash,
					Line:     tok.line,
					Rule:     "img-missing-alt",
					Message:  "<img> element is missing an alt attribute",
				})
			}
			if srcVal, ok := tok.attr("src"); ok {
				if f, broken := checkRelativeWebAsset(absWorkdir, canonWorkdir, fileDir, relSlash, tok.line, "src", srcVal); broken {
					findings = append(findings, VisualReviewerFinding{
						Severity: f.Severity,
						File:     f.File,
						Line:     f.Line,
						Rule:     "broken-local-asset",
						Message:  f.Message,
					})
				}
			}
		case "a":
			if hrefVal, ok := tok.attr("href"); ok {
				trimmedHref := strings.TrimSpace(hrefVal)
				if strings.HasPrefix(trimmedHref, "#") && len(trimmedHref) > 1 {
					lowerHref := strings.ToLower(trimmedHref)
					if strings.Contains(lowerHref, "main") || strings.Contains(lowerHref, "content") || strings.Contains(lowerHref, "skip") {
						hasSkipLink = true
					}
				}
				if f, broken := checkRelativeWebAsset(absWorkdir, canonWorkdir, fileDir, relSlash, tok.line, "href", hrefVal); broken {
					findings = append(findings, VisualReviewerFinding{
						Severity: f.Severity,
						File:     f.File,
						Line:     f.Line,
						Rule:     "broken-local-asset",
						Message:  f.Message,
					})
				}
			}
		case "link", "script", "source":
			attrName := "src"
			if tok.name == "link" {
				attrName = "href"
			}
			if val, ok := tok.attr(attrName); ok {
				if f, broken := checkRelativeWebAsset(absWorkdir, canonWorkdir, fileDir, relSlash, tok.line, attrName, val); broken {
					findings = append(findings, VisualReviewerFinding{
						Severity: f.Severity,
						File:     f.File,
						Line:     f.Line,
						Rule:     "broken-local-asset",
						Message:  f.Message,
					})
				}
			}
		}
	}

	if !hasViewportMeta {
		findings = append(findings, VisualReviewerFinding{
			Severity: VisualSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "missing-viewport-meta",
			Message:  "missing <meta name=\"viewport\" content=\"...\"> tag",
		})
	}
	if hasBody && hasNav && !hasSkipLink {
		findings = append(findings, VisualReviewerFinding{
			Severity: VisualSeverityAdvisory,
			File:     relSlash,
			Line:     1,
			Rule:     "missing-skip-link",
			Message:  "page with <nav> has no skip-to-content link (#main/#content)",
		})
	}
	findings = append(findings, checkOutlineNone(content, relSlash)...)
	return findings, nil
}

func checkVisualCSSFile(path, relSlash string) ([]VisualReviewerFinding, error) {
	raw, err := readWebAgencyBounded(path, MaxWebAgencyFileBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relSlash, err)
	}
	if !utf8.Valid(raw) {
		return []VisualReviewerFinding{{
			Severity: VisualSeverityBlocking,
			File:     relSlash,
			Line:     1,
			Rule:     "utf8",
			Message:  "CSS file is not valid UTF-8",
		}}, nil
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return checkOutlineNone(content, relSlash), nil
}

func checkOutlineNone(content, relSlash string) []VisualReviewerFinding {
	if !cssOutlineNoneRe.MatchString(content) || cssFocusVisibleRe.MatchString(content) {
		return nil
	}
	lines := strings.Split(content, "\n")
	var findings []VisualReviewerFinding
	for i, line := range lines {
		if cssOutlineNoneRe.MatchString(line) {
			findings = append(findings, VisualReviewerFinding{
				Severity: VisualSeverityAdvisory,
				File:     relSlash,
				Line:     i + 1,
				Rule:     "outline-none-no-focus-visible",
				Message:  "outline: none/0 found without a :focus-visible replacement",
			})
		}
	}
	return findings
}

func runVisualPlaywrightPass(canonWorkdir string, opts VisualReviewerCheckOptions) (PlaywrightRunResult, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		outDir = filepath.Join(canonWorkdir, ".bsq", "visual-review")
	}

	targetURL := strings.TrimSpace(opts.PreviewURL)
	var cleanup func()
	if targetURL == "" && strings.TrimSpace(opts.PreviewCommand) != "" {
		startedURL, stopFn, err := startPreviewCommand(canonWorkdir, opts.PreviewCommand, getenv)
		if err != nil {
			return PlaywrightRunResult{}, err
		}
		targetURL = startedURL
		cleanup = stopFn
	} else if targetURL == "" {
		siteDir := filepath.Join(canonWorkdir, "site")
		startedURL, stopFn, err := startStaticSiteServer(siteDir, getenv)
		if err != nil {
			return PlaywrightRunResult{}, err
		}
		targetURL = startedURL
		cleanup = stopFn
	}
	if cleanup != nil {
		defer cleanup()
	}

	if err := validatePreviewURL(targetURL); err != nil {
		return PlaywrightRunResult{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), visualPlaywrightTimeout)
	defer cancel()

	if opts.PlaywrightRunner != nil {
		return opts.PlaywrightRunner(ctx, PlaywrightRunRequest{
			URL:     targetURL,
			Workdir: canonWorkdir,
			OutDir:  outDir,
		})
	}

	return executeEmbeddedPlaywright(ctx, PlaywrightRunRequest{
		URL:     targetURL,
		Workdir: canonWorkdir,
		OutDir:  outDir,
	}, getenv, lookPath)
}

func validatePreviewURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid preview URL %q: %w", raw, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("invalid preview URL scheme %q (must be http or https)", parsed.Scheme)
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("invalid preview URL %q: missing host", raw)
	}
	return nil
}

func resolveEphemeralHTTPPort(getenv func(string) string) (int, error) {
	if getenv != nil {
		if raw := strings.TrimSpace(getenv("BSQ_PORT_HTTP")); raw != "" {
			if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= 65535 {
				return p, nil
			}
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("allocate ephemeral HTTP port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func startStaticSiteServer(siteDir string, getenv func(string) string) (string, func(), error) {
	addr := "127.0.0.1:0"
	if getenv != nil {
		if raw := strings.TrimSpace(getenv("BSQ_PORT_HTTP")); raw != "" {
			if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= 65535 {
				addr = fmt.Sprintf("127.0.0.1:%d", p)
			}
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil && addr != "127.0.0.1:0" {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return "", nil, fmt.Errorf("start static preview server: %w", err)
	}
	srv := &http.Server{
		Handler:           http.FileServer(http.Dir(siteDir)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	previewURL := fmt.Sprintf("http://%s/", ln.Addr().String())
	cleanup := func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}
	return previewURL, cleanup, nil
}

func startPreviewCommand(workdir, command string, getenv func(string) string) (string, func(), error) {
	port, err := resolveEphemeralHTTPPort(getenv)
	if err != nil {
		return "", nil, err
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = workdir
	setProcessGroup(cmd)

	env := os.Environ()
	env = append(env, fmt.Sprintf("BSQ_PORT_HTTP=%d", port), fmt.Sprintf("PORT=%d", port))
	cmd.Env = env

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Start(); err != nil {
		return "", nil, fmt.Errorf("start preview command %q: %w", command, err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	cleanup := func() {
		killProcessGroup(cmd)
		select {
		case <-waitDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	previewURL := fmt.Sprintf("http://127.0.0.1:%d/", port)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(visualPreviewReadyTimeout)
	for time.Now().Before(deadline) {
		select {
		case wErr := <-waitDone:
			return "", nil, fmt.Errorf("preview command %q exited early (%v): %s", command, wErr, strings.TrimSpace(out.String()))
		default:
		}
		resp, reqErr := client.Get(previewURL)
		if reqErr == nil {
			_ = resp.Body.Close()
			return previewURL, cleanup, nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	cleanup()
	return "", nil, fmt.Errorf("preview command %q did not become ready at %s within %s", command, previewURL, visualPreviewReadyTimeout)
}

func executeEmbeddedPlaywright(
	ctx context.Context,
	req PlaywrightRunRequest,
	getenv func(string) string,
	lookPath func(string) (string, error),
) (PlaywrightRunResult, error) {
	pyBin := strings.TrimSpace(getenv("BSQ_PLAYWRIGHT_PYTHON"))
	if pyBin == "" {
		if p, err := lookPath("python3"); err == nil {
			pyBin = p
		}
	}
	if pyBin == "" {
		return PlaywrightRunResult{
			Skipped:    true,
			SkipReason: "python3/playwright unavailable in PATH",
		}, nil
	}

	if err := exec.CommandContext(ctx, pyBin, "-c", "import playwright.sync_api").Run(); err != nil {
		return PlaywrightRunResult{
			Skipped:    true,
			SkipReason: "playwright Python package not installed",
		}, nil
	}

	if err := os.MkdirAll(req.OutDir, 0o755); err != nil {
		return PlaywrightRunResult{}, fmt.Errorf("create visual review output dir %q: %w", req.OutDir, err)
	}

	scriptFile, err := os.CreateTemp("", "bsq-visual-reviewer-*.py")
	if err != nil {
		return PlaywrightRunResult{}, fmt.Errorf("create temporary playwright script: %w", err)
	}
	scriptPath := scriptFile.Name()
	defer func() { _ = os.Remove(scriptPath) }()

	if _, err := scriptFile.WriteString(embeddedPlaywrightPythonScript); err != nil {
		_ = scriptFile.Close()
		return PlaywrightRunResult{}, fmt.Errorf("write temporary playwright script: %w", err)
	}
	_ = scriptFile.Close()

	cmd := exec.CommandContext(ctx, pyBin, scriptPath, req.URL, req.OutDir)
	cmd.Dir = req.Workdir
	setProcessGroup(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		killProcessGroup(cmd)
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if strings.Contains(msg, "Executable doesn't exist") || strings.Contains(msg, "BrowserType.launch") {
			return PlaywrightRunResult{
				Skipped:    true,
				SkipReason: "playwright Chromium browser binary unavailable",
			}, nil
		}
		return PlaywrightRunResult{}, fmt.Errorf("playwright visual check failed: %s", msg)
	}

	var parsed PlaywrightRunResult
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return PlaywrightRunResult{}, fmt.Errorf("parse playwright visual output: %w", err)
	}
	return parsed, nil
}

func sortVisualFindings(findings []VisualReviewerFinding) {
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Viewport != b.Viewport {
			return a.Viewport < b.Viewport
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		return a.Rule < b.Rule
	})
}

const embeddedPlaywrightPythonScript = `import json
import os
import sys
from playwright.sync_api import sync_playwright

url = sys.argv[1]
out_dir = sys.argv[2]

VIEWPORTS = [
    ("desktop-1440x900", 1440, 900),
    ("mobile-390x844", 390, 844),
]

DOM_AUDIT_JS = """(vpName) => {
  const findings = [];
  const docEl = document.documentElement;
  if (docEl && docEl.scrollWidth > docEl.clientWidth + 1) {
    findings.push({
      severity: "BLOCKING",
      file: vpName,
      line: 1,
      rule: "horizontal-overflow",
      viewport: vpName,
      message: "horizontal overflow detected: scrollWidth=" + docEl.scrollWidth + " > clientWidth=" + docEl.clientWidth
    });
  }

  for (const img of document.querySelectorAll("img")) {
    const style = window.getComputedStyle(img);
    if (style.display === "none" || style.visibility === "hidden") continue;
    if (!img.complete || img.naturalWidth === 0) {
      findings.push({
        severity: "BLOCKING",
        file: vpName,
        line: 1,
        rule: "broken-image",
        viewport: vpName,
        message: "broken image: src=" + (img.getAttribute("src") || "(none)")
      });
    }
  }

  for (const hdr of document.querySelectorAll("header, nav")) {
    const hs = window.getComputedStyle(hdr);
    if (hs.display === "none" || hs.visibility === "hidden") continue;
    const hr = hdr.getBoundingClientRect();
    if (hr.width === 0 || hr.height === 0) {
      findings.push({
        severity: "BLOCKING",
        file: vpName,
        line: 1,
        rule: "header-compression",
        viewport: vpName,
        message: hdr.tagName.toLowerCase() + " has zero rendered dimensions (" + hr.width + "x" + hr.height + ")"
      });
    }
  }

  for (const nav of document.querySelectorAll("nav")) {
    const ns = window.getComputedStyle(nav);
    if (ns.display === "none" || ns.visibility === "hidden") continue;
    const links = Array.from(nav.querySelectorAll("a, button")).filter(el => {
      const s = window.getComputedStyle(el);
      if (s.display === "none" || s.visibility === "hidden") return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    });
    for (const lnk of links) {
      if (lnk.getClientRects().length > 1) {
        findings.push({
          severity: "BLOCKING",
          file: vpName,
          line: 1,
          rule: "nav-item-wrap",
          viewport: vpName,
          message: "nav item wrapped onto multiple lines: \"" + (lnk.textContent || "").trim().slice(0, 40) + "\""
        });
      }
    }
    for (let i = 0; i < links.length; i++) {
      for (let j = i + 1; j < links.length; j++) {
        const a = links[i].getBoundingClientRect();
        const b = links[j].getBoundingClientRect();
        const xOverlap = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const yOverlap = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (xOverlap > 2 && yOverlap > 2) {
          findings.push({
            severity: "BLOCKING",
            file: vpName,
            line: 1,
            rule: "nav-item-overlap",
            viewport: vpName,
            message: "overlapping nav controls detected"
          });
        }
      }
    }
  }

  function parseRGBA(str) {
    const m = str && str.match(/rgba?\\((\\d+),\\s*(\\d+),\\s*(\\d+)(?:,\\s*([\\d.]+))?\\)/);
    if (!m) return null;
    return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] !== undefined ? Number(m[4]) : 1];
  }
  function relLum(rgb) {
    const c = rgb.slice(0, 3).map(v => {
      const s = v / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
  }
  function effectiveBg(el) {
    let cur = el;
    while (cur && cur.nodeType === 1) {
      const cs = window.getComputedStyle(cur);
      if (cs.backgroundImage && cs.backgroundImage !== "none") {
        return { indeterminate: true };
      }
      const bg = parseRGBA(cs.backgroundColor);
      if (bg && bg[3] >= 0.99) {
        return { rgb: bg };
      }
      cur = cur.parentElement;
    }
    return { rgb: [255, 255, 255, 1] };
  }

  let reportedIndeterminate = false;
  let contrastFailures = 0;
  for (const el of document.querySelectorAll("p, a, button, h1, h2, h3, h4, h5, h6, li, label")) {
    const text = (el.textContent || "").trim();
    if (!text) continue;
    const cs = window.getComputedStyle(el);
    if (cs.display === "none" || cs.visibility === "hidden" || Number(cs.opacity) === 0) continue;
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 || rect.height === 0) continue;

    const fg = parseRGBA(cs.color);
    const bgInfo = effectiveBg(el);
    if (bgInfo.indeterminate) {
      if (!reportedIndeterminate) {
        reportedIndeterminate = true;
        findings.push({
          severity: "ADVISORY",
          file: vpName,
          line: 1,
          rule: "indeterminate-contrast",
          viewport: vpName,
          message: "text rendered over gradient or background image; verify contrast manually"
        });
      }
      continue;
    }
    if (fg && bgInfo.rgb) {
      const l1 = relLum(fg);
      const l2 = relLum(bgInfo.rgb);
      const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      const fontSize = parseFloat(cs.fontSize) || 16;
      const fontWeight = parseInt(cs.fontWeight, 10) || 400;
      const isLarge = fontSize >= 24 || (fontSize >= 18.66 && fontWeight >= 700);
      const minRatio = isLarge ? 3.0 : 4.5;
      if (ratio < minRatio && contrastFailures < 5) {
        contrastFailures++;
        findings.push({
          severity: "BLOCKING",
          file: vpName,
          line: 1,
          rule: "wcag-contrast",
          viewport: vpName,
          message: "contrast ratio " + ratio.toFixed(2) + ":1 below " + minRatio + ":1 for \"" + text.slice(0, 32) + "\""
        });
      }
    }
  }

  for (const p of document.querySelectorAll("p")) {
    const text = (p.textContent || "").trim();
    const r = p.getBoundingClientRect();
    if (text.length > 120 && r.width > 900) {
      findings.push({
        severity: "ADVISORY",
        file: vpName,
        line: 1,
        rule: "long-line-length",
        viewport: vpName,
        message: "paragraph width " + Math.round(r.width) + "px may exceed comfortable reading measure"
      });
      break;
    }
  }

  return findings;
}"""

findings = []
artifacts = []

with sync_playwright() as p:
    browser = p.chromium.launch(headless=True)
    try:
        for vp_name, width, height in VIEWPORTS:
            context = browser.new_context(viewport={"width": width, "height": height})
            page = context.new_page()
            console_errors = []
            page_errors = []
            http_errors = []

            page.on("console", lambda msg: console_errors.append(msg.text) if msg.type == "error" else None)
            page.on("pageerror", lambda err: page_errors.append(str(err)))
            page.on("response", lambda resp: http_errors.append(f"{resp.status} {resp.url}") if resp.status >= 400 else None)

            page.goto(url, wait_until="networkidle", timeout=20000)
            shot_path = os.path.join(out_dir, f"{vp_name}.png")
            page.screenshot(path=shot_path, full_page=True)
            artifacts.append(shot_path)

            dom_findings = page.evaluate(DOM_AUDIT_JS, vp_name)
            findings.extend(dom_findings)

            for err_msg in console_errors[:5]:
                findings.append({
                    "severity": "BLOCKING",
                    "file": vp_name,
                    "line": 1,
                    "rule": "console-error",
                    "viewport": vp_name,
                    "message": f"console error: {err_msg}",
                })
            for err_msg in page_errors[:5]:
                findings.append({
                    "severity": "BLOCKING",
                    "file": vp_name,
                    "line": 1,
                    "rule": "page-error",
                    "viewport": vp_name,
                    "message": f"uncaught pageerror: {err_msg}",
                })
            for http_msg in http_errors[:5]:
                findings.append({
                    "severity": "BLOCKING",
                    "file": vp_name,
                    "line": 1,
                    "rule": "http-error",
                    "viewport": vp_name,
                    "message": f"failed HTTP response: {http_msg}",
                })

            context.close()
    finally:
        browser.close()

print(json.dumps({"findings": findings, "artifacts": artifacts}))
`
