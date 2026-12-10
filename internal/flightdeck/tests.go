package flightdeck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/rexosc"
)

// DetectTestCommand picks the right test command for workdir.
// Precedence: explicit override -> .flightdeck.env -> scripts/flightdeck_test.sh ->
// scripts/test.sh -> Makefile (test:) -> go.mod -> pytest -> package.json.
func DetectTestCommand(workdir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	if envCmd := ReadFlightdeckEnvKey(workdir, "FLIGHTDECK_TEST_CMD"); envCmd != "" {
		return envCmd
	}
	isExec := func(rel string) bool {
		info, err := os.Stat(filepath.Join(workdir, rel))
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(workdir, rel))
		return err == nil
	}
	if isExec("scripts/flightdeck_test.sh") {
		return "./scripts/flightdeck_test.sh"
	}
	if isExec("scripts/test.sh") {
		return "./scripts/test.sh"
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "Makefile")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "test:") {
				return "make test"
			}
		}
	}
	if exists("go.mod") {
		return "go test -timeout 2m ./..."
	}
	if exists("pyproject.toml") || exists("pytest.ini") || exists("conftest.py") {
		if _, err := exec.LookPath("uv"); err == nil {
			return "uv run pytest"
		}
		return "pytest"
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) == nil && pkg.Scripts["test"] != "" {
			return "npm test"
		}
	}
	return ""
}

// RepoFingerprint hashes git HEAD (if present), git status + dirty file mtimes,
// and key root project files so tests trigger even on greenfield repos with no commits.
func RepoFingerprint(workdir string) string {
	h := sha256.New()
	wrote := false

	if head, err := exec.Command("git", "-C", workdir, "rev-parse", "HEAD").Output(); err == nil {
		h.Write(head)
		wrote = true
	}
	if st, err := exec.Command("git", "-C", workdir, "status", "--porcelain").Output(); err == nil {
		h.Write(st)
		wrote = true
		for _, line := range strings.Split(strings.TrimSpace(string(st)), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			rel := fields[len(fields)-1]
			if info, err := os.Stat(filepath.Join(workdir, rel)); err == nil {
				fmt.Fprintf(h, "%s:%d:%d\n", rel, info.ModTime().UnixNano(), info.Size())
			}
		}
	}

	// Always hash key project trigger files so greenfield additions wake up the runner.
	for _, rel := range []string{".flightdeck.env", "scripts/flightdeck_test.sh", "scripts/test.sh", "Makefile", "go.mod", "pyproject.toml", "package.json"} {
		if info, err := os.Stat(filepath.Join(workdir, rel)); err == nil {
			fmt.Fprintf(h, "key:%s:%d:%d:%d\n", rel, info.ModTime().UnixNano(), info.Size(), info.Mode())
			wrote = true
		}
	}

	if !wrote {
		// Non-git empty/greenfield directory fallback: hash top-level entries.
		if entries, err := os.ReadDir(workdir); err == nil {
			for _, e := range entries {
				if info, err := e.Info(); err == nil {
					fmt.Fprintf(h, "dir:%s:%d:%d\n", e.Name(), info.ModTime().UnixNano(), info.Size())
					wrote = true
				}
			}
		}
	}

	if !wrote {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DefaultTestTimeout resolves the per-run timeout for workdir.
// Precedence: FLIGHTDECK_TEST_TIMEOUT env var -> .flightdeck.env FLIGHTDECK_TEST_TIMEOUT -> 5m on linux/arm64 -> 3m default.
func DefaultTestTimeout(workdir string) time.Duration {
	return defaultTestTimeoutFor(runtime.GOOS, runtime.GOARCH, workdir, os.Getenv)
}

func defaultTestTimeoutFor(goos, goarch, workdir string, getenv func(string) string) time.Duration {
	if getenv != nil {
		if v := strings.TrimSpace(getenv("FLIGHTDECK_TEST_TIMEOUT")); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				return d
			}
		}
	}
	if workdir != "" {
		if v := strings.TrimSpace(ReadFlightdeckEnvKey(workdir, "FLIGHTDECK_TEST_TIMEOUT")); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				return d
			}
		}
	}
	if goos == "linux" && goarch == "arm64" {
		return 5 * time.Minute
	}
	return 3 * time.Minute
}

// TestResult holds the latest test run state.
type TestResult struct {
	Status   string // PASS, FAIL, TIMEOUT, RUNNING, NONE
	Cmd      string
	LastRun  time.Time
	Duration time.Duration
	Output   string
}

// RenderTestBoard formats the test dashboard screen.
func RenderTestBoard(res TestResult, now time.Time) string {
	var badge string
	switch res.Status {
	case "PASS":
		badge = "\033[1;32m● PASS\033[0m"
	case "FAIL":
		badge = "\033[1;31m● FAIL\033[0m"
	case "TIMEOUT":
		badge = "\033[1;33m▲ TIMEOUT\033[0m"
	case "RUNNING":
		badge = "\033[1;33m◌ RUNNING…\033[0m"
	default:
		badge = "\033[1;90m○ NO TEST RUNNER\033[0m"
	}

	clock := "--:--:--"
	ago := "never"
	if !res.LastRun.IsZero() {
		clock = res.LastRun.Format("15:04:05")
		ago = shortAgo(now, res.LastRun)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\033[1;36mTESTS\033[0m  %s  •  Last run: %s (%s)  •  %s\n",
		badge, clock, ago, res.Duration.Round(100*time.Millisecond))
	if res.Cmd != "" {
		fmt.Fprintf(&b, "\033[90mcmd: %s  (press r to re-run)\033[0m\n", res.Cmd)
	} else {
		b.WriteString("\033[90mSet FLIGHTDECK_TEST_CMD or add go.mod / Makefile / pytest\033[0m\n")
	}
	b.WriteString("\033[90m──────────────────────────────────────────────────────────────────────────\033[0m\n")

	if res.Output != "" {
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		if len(lines) > 18 {
			lines = lines[len(lines)-18:]
		}
		b.WriteString(strings.Join(lines, "\n") + "\n")
	} else if res.Status == "RUNNING" {
		b.WriteString("Running test suite...\n")
	}
	return b.String()
}

// RunTestBoard runs the auto-updating test pane loop (or once if once=true).
func RunTestBoard(workdir, cmdOverride string, poll, timeout time.Duration, once bool, out io.Writer) int {
	if poll <= 0 {
		poll = 3 * time.Second
	}
	if timeout <= 0 {
		timeout = DefaultTestTimeout(workdir)
	}

	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
		defer fmt.Fprint(out, rexosc.FormatClear(""))
	}

	var res TestResult
	lastOSC := ""
	draw := func() {
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderTestBoard(res, time.Now()))
		if !once {
			if osc := FormatTestStatusOSC(res); osc != "" && osc != lastOSC {
				_, _ = fmt.Fprint(out, osc)
				lastOSC = osc
			}
		}
	}

	execTests := func() {
		cmdStr := DetectTestCommand(workdir, cmdOverride)
		res.Cmd = cmdStr
		if cmdStr == "" {
			res.Status = "NONE"
			res.Output = ""
			draw()
			return
		}
		if cmdOverride == "" && strings.HasPrefix(cmdStr, "go test") && !hasGoSourceFiles(workdir) {
			res.Status = "NONE"
			res.Output = "no Go files yet\n"
			draw()
			return
		}
		res.Status = "RUNNING"
		draw()

		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c := exec.CommandContext(ctx, "bash", "-lc", cmdStr)
		c.Dir = workdir
		raw, err := c.CombinedOutput()
		res.Duration = time.Since(start)
		res.LastRun = time.Now()
		res.Output = string(raw)
		if ctx.Err() == context.DeadlineExceeded {
			res.Status = "TIMEOUT"
			res.Output = strings.TrimRight(res.Output, "\n") + fmt.Sprintf("\n[flightdeck] test command timed out after %s\n", timeout)
		} else if isNoGoPackagesOutput(res.Output) {
			res.Status = "NONE"
		} else if err != nil {
			res.Status = "FAIL"
		} else {
			res.Status = "PASS"
		}
		draw()
	}

	lastFP := RepoFingerprint(workdir)
	execTests()
	if once {
		switch res.Status {
		case "TIMEOUT":
			return 124
		case "FAIL":
			return 1
		default:
			return 0
		}
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	keyCh := startKeyReader()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lastDraw := time.Now()

	for {
		select {
		case <-sigCh:
			return 0
		case k := <-keyCh:
			if k == 'r' || k == 'R' {
				lastFP = RepoFingerprint(workdir)
				execTests()
				lastDraw = time.Now()
			}
		case <-ticker.C:
			fp := RepoFingerprint(workdir)
			if fp != "" && fp != lastFP {
				lastFP = fp
				execTests()
				lastDraw = time.Now()
				continue
			}
			if time.Since(lastDraw) >= 15*time.Second {
				draw()
				lastDraw = time.Now()
			}
		}
	}
}

// FormatTestStatusOSC formats a TestResult as a Rex OSC 7501 status sequence
// for app=flightdeck-tests.
func FormatTestStatusOSC(res TestResult) string {
	title := formatTestStatusTitle(res)
	switch res.Status {
	case "RUNNING":
		return rexosc.FormatStatus(rexosc.StatusRecord{
			State: "working",
			App:   "flightdeck-tests",
			Title: title,
			Msg:   res.Cmd,
		})
	case "PASS":
		return rexosc.FormatStatus(rexosc.StatusRecord{
			State: "done",
			App:   "flightdeck-tests",
			Title: title,
			Msg:   fmt.Sprintf("PASS (%s)", res.Duration.Round(100*time.Millisecond)),
		})
	case "TIMEOUT":
		return rexosc.FormatStatus(rexosc.StatusRecord{
			State: "blocked",
			App:   "flightdeck-tests",
			Title: title,
			Msg:   fmt.Sprintf("TIMEOUT (%s)", res.Duration.Round(100*time.Millisecond)),
		})
	case "FAIL":
		msg := summariseTestFailure(res.Output)
		if msg == "" {
			msg = "FAIL"
		}
		return rexosc.FormatStatus(rexosc.StatusRecord{
			State: "error",
			App:   "flightdeck-tests",
			Title: title,
			Msg:   msg,
		})
	default:
		return rexosc.FormatStatus(rexosc.StatusRecord{
			State: "idle",
			App:   "flightdeck-tests",
			Title: title,
			Msg:   "no test runner",
		})
	}
}

func formatTestStatusTitle(res TestResult) string {
	var parts []string
	if !res.LastRun.IsZero() {
		parts = append(parts, "at="+res.LastRun.UTC().Format(time.RFC3339))
	}
	if res.Status == "FAIL" {
		if pkgHint := summariseFailingPackages(res.Output); pkgHint != "" {
			parts = append(parts, "fail="+pkgHint)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return rexosc.SanitiseSingleLine(strings.Join(parts, ";"), 192)
}

func summariseFailingPackages(output string) string {
	var pkgs []string
	seen := make(map[string]bool)
	var firstTest string

	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if firstTest == "" && strings.HasPrefix(line, "--- FAIL:") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "--- FAIL:"))
			if fields := strings.Fields(rest); len(fields) > 0 {
				firstTest = fields[0]
			}
			continue
		}

		var target string
		switch {
		case strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "FAIL "):
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "FAIL" {
				target = fields[1]
			}
		case strings.HasPrefix(line, "FAILED "):
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "FAILED" {
				target, _, _ = strings.Cut(fields[1], "::")
			}
		}
		if target == "" || strings.HasPrefix(target, "[") {
			continue
		}
		short := shortenPackagePath(target)
		if short != "" && !seen[short] {
			seen[short] = true
			pkgs = append(pkgs, short)
		}
	}

	if len(pkgs) == 0 {
		return firstTest
	}
	if len(pkgs) == 1 {
		return pkgs[0]
	}
	return fmt.Sprintf("%s (+%d)", pkgs[0], len(pkgs)-1)
}

func shortenPackagePath(target string) string {
	target = strings.TrimPrefix(strings.TrimSpace(target), "./")
	if target == "" {
		return ""
	}
	parts := strings.Split(target, "/")
	if len(parts) > 2 {
		return strings.Join(parts[len(parts)-2:], "/")
	}
	return target
}

func summariseTestFailure(output string) string {
	lines := strings.Split(output, "\n")
	var firstFAIL string
	var lastNonEmpty string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lastNonEmpty = line
		if strings.HasPrefix(line, "--- FAIL:") {
			return rexosc.SanitiseSingleLine(line, 512)
		}
		if firstFAIL == "" && strings.HasPrefix(line, "FAIL") {
			firstFAIL = line
		}
	}
	if firstFAIL != "" {
		return rexosc.SanitiseSingleLine(firstFAIL, 512)
	}
	if lastNonEmpty != "" {
		return rexosc.SanitiseSingleLine(lastNonEmpty, 512)
	}
	return ""
}

func hasGoSourceFiles(workdir string) bool {
	found := false
	_ = filepath.WalkDir(workdir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func isNoGoPackagesOutput(output string) bool {
	return strings.Contains(output, "no packages to test") ||
		strings.Contains(output, "matched no packages")
}
