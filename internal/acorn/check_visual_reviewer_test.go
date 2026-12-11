package acorn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckVisualReviewer_StaticChecks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "style.css"), []byte("button:focus-visible { outline: 2px solid #000; }\nbutton { outline: none; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	validHTML := `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="style.css">
  <title>Test</title>
</head>
<body>
  <a href="#main">Skip to content</a>
  <nav><a href="#main">Home</a></nav>
  <main id="main"><img src="logo.png" alt="Logo"></main>
</body>
</html>
`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(validHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := CheckVisualReviewer(dir, VisualReviewerCheckOptions{})
	if err != nil {
		t.Fatalf("CheckVisualReviewer valid error = %v", err)
	}
	if !rep.Passed || rep.FilesChecked != 2 || len(rep.Findings) != 0 {
		t.Fatalf("expected clean pass with 2 files, got %+v", rep)
	}

	// Introduce missing viewport meta, missing img alt, broken local asset, and outline: none without focus-visible.
	badHTML := `<!doctype html>
<html>
<body>
  <img src="missing.png">
</body>
</html>
`
	if err := os.WriteFile(filepath.Join(dir, "bad.html"), []byte(badHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.css"), []byte("a { outline: none; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	failRep, err := CheckVisualReviewer(dir, VisualReviewerCheckOptions{})
	if err != nil {
		t.Fatalf("CheckVisualReviewer fail case error = %v", err)
	}
	if failRep.Passed {
		t.Fatalf("expected failing report, got %+v", failRep)
	}
	rules := map[string]string{}
	for _, f := range failRep.Findings {
		rules[f.Rule] = f.Severity
	}
	for _, want := range []string{"missing-viewport-meta", "img-missing-alt", "broken-local-asset", "outline-none-no-focus-visible"} {
		if _, ok := rules[want]; !ok {
			t.Errorf("expected rule %q in findings %+v", want, failRep.Findings)
		}
	}
	if rules["outline-none-no-focus-visible"] != VisualSeverityAdvisory {
		t.Errorf("outline-none-no-focus-visible severity = %q, want ADVISORY", rules["outline-none-no-focus-visible"])
	}
}

func TestCheckVisualReviewer_GracefulSkipWhenPlaywrightMissing(t *testing.T) {
	dir := t.TempDir()
	siteDir := filepath.Join(dir, "site")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	html := `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width, initial-scale=1"></head><body><h1>OK</h1></body></html>`
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte(html), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := CheckVisualReviewer(dir, VisualReviewerCheckOptions{
		Getenv: func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			return "", errors.New("not found")
		},
	})
	if err != nil {
		t.Fatalf("CheckVisualReviewer error = %v", err)
	}
	if !rep.Passed {
		t.Fatalf("expected Passed=true when Playwright unavailable, got %+v", rep)
	}
	if !rep.PlaywrightSkipped || rep.SkipReason == "" {
		t.Fatalf("expected PlaywrightSkipped=true with SkipReason, got %+v", rep)
	}

	// Also verify explicit SkipPlaywright flag.
	skipRep, err := CheckVisualReviewer(dir, VisualReviewerCheckOptions{
		SkipPlaywright: true,
	})
	if err != nil {
		t.Fatalf("CheckVisualReviewer SkipPlaywright error = %v", err)
	}
	if !skipRep.Passed || !skipRep.PlaywrightSkipped || !strings.Contains(skipRep.SkipReason, "--skip-playwright") {
		t.Fatalf("unexpected SkipPlaywright report: %+v", skipRep)
	}
}

func TestCheckVisualReviewer_StaticServerAndInjectedPlaywright(t *testing.T) {
	dir := t.TempDir()
	siteDir := filepath.Join(dir, "site")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	html := `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width, initial-scale=1"></head><body><h1>Hello</h1></body></html>`
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte(html), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(dir, "artifacts")
	var seenURL string
	var seenOutDir string
	rep, err := CheckVisualReviewer(dir, VisualReviewerCheckOptions{
		OutDir: outDir,
		PlaywrightRunner: func(_ context.Context, req PlaywrightRunRequest) (PlaywrightRunResult, error) {
			seenURL = req.URL
			seenOutDir = req.OutDir
			resp, getErr := http.Get(req.URL)
			if getErr != nil {
				return PlaywrightRunResult{}, fmt.Errorf("fetch static server %s: %w", req.URL, getErr)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return PlaywrightRunResult{}, fmt.Errorf("unexpected status %d", resp.StatusCode)
			}
			return PlaywrightRunResult{
				Artifacts: []string{
					filepath.Join(req.OutDir, "desktop-1440x900.png"),
					filepath.Join(req.OutDir, "mobile-390x844.png"),
				},
				Findings: []VisualReviewerFinding{
					{
						Severity: VisualSeverityBlocking,
						File:     "mobile-390x844",
						Line:     1,
						Rule:     "horizontal-overflow",
						Viewport: "mobile-390x844",
						Message:  "horizontal overflow detected",
					},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("CheckVisualReviewer error = %v", err)
	}
	if !strings.HasPrefix(seenURL, "http://127.0.0.1:") {
		t.Errorf("expected loopback URL, got %q", seenURL)
	}
	if seenOutDir != outDir {
		t.Errorf("OutDir = %q, want %q", seenOutDir, outDir)
	}
	if rep.Passed {
		t.Fatalf("expected Passed=false on blocking Playwright finding, got %+v", rep)
	}
	if len(rep.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts, got %v", rep.Artifacts)
	}
}

func TestStartPreviewCommand_EphemeralPortAndPGIDCleanup(t *testing.T) {
	dir := t.TempDir()
	// Start a minimal HTTP responder using python3 or sh/nc? Skip if python3 unavailable.
	pyPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable; skipping live preview server PGID test (#281)")
	}
	_ = pyPath

	cmdStr := `python3 -m http.server "$BSQ_PORT_HTTP" --bind 127.0.0.1`
	previewURL, cleanup, err := startPreviewCommand(dir, cmdStr, func(string) string { return "" })
	if err != nil {
		t.Fatalf("startPreviewCommand error = %v", err)
	}
	resp, getErr := http.Get(previewURL)
	if getErr != nil {
		cleanup()
		t.Fatalf("GET %s error = %v", previewURL, getErr)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cleanup()
		t.Fatalf("GET %s status = %d, want 200", previewURL, resp.StatusCode)
	}

	cleanup()

	// After cleanup, the server port must no longer accept connections.
	if _, err := http.Get(previewURL); err == nil {
		t.Fatalf("expected connection refused after PGID cleanup on %s", previewURL)
	}
}
