package bsq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

// DetectTestCommand picks the right test command for workdir.
// Precedence: explicit override -> bsq.env (.bsq.env / .flightdeck.env) -> scripts/flightdeck_test.sh ->
// scripts/test.sh -> Makefile (test:) -> go.mod -> pytest -> package.json.
func DetectTestCommand(workdir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	if envCmd := ReadEnvKeyDual(workdir, "FLIGHTDECK_TEST_CMD"); envCmd != "" {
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
	for _, rel := range append(RepoEnvFileNames(), "scripts/flightdeck_test.sh", "scripts/test.sh", "Makefile", "go.mod", "pyproject.toml", "package.json") {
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
// Precedence: BSQ_TEST_TIMEOUT / FLIGHTDECK_TEST_TIMEOUT env var -> bsq.env (.bsq.env / .flightdeck.env) -> 5m on linux/arm64 -> 3m default.
func DefaultTestTimeout(workdir string) time.Duration {
	return defaultTestTimeoutFor(runtime.GOOS, runtime.GOARCH, workdir, os.Getenv)
}

func defaultTestTimeoutFor(goos, goarch, workdir string, getenv func(string) string) time.Duration {
	fallback := DefaultTestTimeoutDefault
	if goos == "linux" && goarch == "arm64" {
		fallback = DefaultTestTimeoutARM64
	}
	return ResolveDurationConfig(nil, workdir, EnvTestTimeout, fallback, false, getenv)
}

// TestResult holds the latest test run state.
type TestResult struct {
	Status   string // PASS, FAIL, TIMEOUT, RUNNING, NONE
	Cmd      string
	LastRun  time.Time
	Duration time.Duration
	Output   string
}

// RenderTestBoard formats the test dashboard screen using the detected terminal size.
func RenderTestBoard(res TestResult, now time.Time) string {
	width, height := detectTestBoardSize()
	return RenderTestBoardWithSize(res, now, width, height)
}

// RenderTestBoardWithSize formats the test dashboard screen for a given pane width and height.
// When res.Status is "FAIL", failing "--- FAIL:" and "FAIL\t<pkg>" lines are pinned at the bottom
// so failure names do not scroll off narrow or short panes.
func RenderTestBoardWithSize(res TestResult, now time.Time, width, height int) string {
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}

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

	sepWidth := 74
	if width < sepWidth {
		sepWidth = width
	}
	if sepWidth < 10 {
		sepWidth = 10
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\033[1;36mTESTS\033[0m  %s  •  Last run: %s (%s)  •  %s\n",
		badge, clock, ago, res.Duration.Round(100*time.Millisecond))
	if res.Cmd != "" {
		fmt.Fprintf(&b, "\033[90mcmd: %s  (press r to re-run)\033[0m\n", res.Cmd)
	} else {
		b.WriteString("\033[90mSet FLIGHTDECK_TEST_CMD or add go.mod / Makefile / pytest\033[0m\n")
	}
	fmt.Fprintf(&b, "\033[90m%s\033[0m\n", strings.Repeat("─", sepWidth))

	maxBodyLines := height - 4
	if maxBodyLines < 3 {
		maxBodyLines = 3
	}
	if maxBodyLines > 18 && height == 24 {
		maxBodyLines = 18
	}

	if res.Output != "" {
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		var pinned []string
		if res.Status == "FAIL" {
			pinnedBudget := maxBodyLines - 1
			if pinnedBudget < 1 {
				pinnedBudget = 1
			}
			pinned = extractPinnedFailures(res.Output, pinnedBudget)
		}

		if len(pinned) > 0 {
			tailBudget := maxBodyLines - 1 - len(pinned)
			if tailBudget > 0 {
				tail := lines
				if len(tail) > tailBudget {
					tail = tail[len(tail)-tailBudget:]
				}
				for _, line := range tail {
					b.WriteString(truncateDisplayLine(line, width) + "\n")
				}
			}
			b.WriteString("\033[1;31m── Failures ──\033[0m\n")
			for _, line := range pinned {
				b.WriteString(truncateDisplayLine(line, width) + "\n")
			}
		} else {
			if len(lines) > maxBodyLines {
				lines = lines[len(lines)-maxBodyLines:]
			}
			for _, line := range lines {
				b.WriteString(truncateDisplayLine(line, width) + "\n")
			}
		}
	} else if res.Status == "RUNNING" {
		b.WriteString("Running test suite...\n")
	}
	return b.String()
}

type pinnedFailureItem struct {
	primary   string
	secondary string
}

func extractPinnedFailures(output string, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	rawLines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	var items []pinnedFailureItem
	for i := 0; i < len(rawLines); i++ {
		trimmed := strings.TrimSpace(rawLines[i])
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			item := pinnedFailureItem{primary: trimmed}
			if i+1 < len(rawLines) {
				nextRaw := rawLines[i+1]
				nextTrim := strings.TrimSpace(nextRaw)
				isIndented := strings.HasPrefix(nextRaw, " ") || strings.HasPrefix(nextRaw, "\t")
				if isIndented && nextTrim != "" &&
					!strings.HasPrefix(nextTrim, "--- ") &&
					!strings.HasPrefix(nextTrim, "=== ") &&
					!strings.HasPrefix(nextTrim, "FAIL") &&
					!strings.HasPrefix(nextTrim, "PASS") &&
					!strings.HasPrefix(nextTrim, "ok ") {
					item.secondary = "  " + nextTrim
				}
			}
			items = append(items, item)
			continue
		}
		if strings.HasPrefix(trimmed, "FAIL\t") || strings.HasPrefix(trimmed, "FAIL ") {
			items = append(items, pinnedFailureItem{primary: trimmed})
		}
	}
	if len(items) == 0 {
		return nil
	}

	var withSecondary []string
	for _, it := range items {
		withSecondary = append(withSecondary, it.primary)
		if it.secondary != "" {
			withSecondary = append(withSecondary, it.secondary)
		}
	}
	if len(withSecondary) <= maxLines {
		return withSecondary
	}

	primaries := make([]string, 0, len(items))
	for _, it := range items {
		primaries = append(primaries, it.primary)
	}
	if len(primaries) <= maxLines {
		return primaries
	}
	if maxLines == 1 {
		return []string{fmt.Sprintf("... (+%d more failures)", len(primaries))}
	}
	kept := append([]string(nil), primaries[:maxLines-1]...)
	kept = append(kept, fmt.Sprintf("... (+%d more failures)", len(primaries)-(maxLines-1)))
	return kept
}

func truncateDisplayLine(line string, maxWidth int) string {
	if maxWidth <= 0 {
		return line
	}
	runes := []rune(line)
	if len(runes) <= maxWidth {
		return line
	}
	if maxWidth == 1 {
		return "…"
	}
	return string(runes[:maxWidth-1]) + "…"
}

func detectTestBoardSize() (width, height int) {
	width, height = 80, 24
	if info, err := os.Stdout.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
		cmd := exec.Command("stty", "size")
		cmd.Stdin = os.Stdout
		if out, err := cmd.Output(); err == nil {
			fields := strings.Fields(string(out))
			if len(fields) == 2 {
				if rows, err := strconv.Atoi(fields[0]); err == nil && rows >= 6 {
					height = rows
				}
				if cols, err := strconv.Atoi(fields[1]); err == nil && cols >= 20 {
					width = cols
				}
				return width, height
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("COLUMNS")); v != "" {
		if cols, err := strconv.Atoi(v); err == nil && cols >= 20 {
			width = cols
		}
	}
	if v := strings.TrimSpace(os.Getenv("LINES")); v != "" {
		if rows, err := strconv.Atoi(v); err == nil && rows >= 6 {
			height = rows
		}
	}
	return width, height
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

		checkRes := RunCheck(context.Background(), cmdStr, CheckRunOptions{
			Workdir: workdir,
			Timeout: timeout,
		})
		res.Duration = checkRes.Duration
		res.LastRun = time.Now()
		res.Output = checkRes.Output
		if checkRes.TimedOut {
			res.Status = "TIMEOUT"
			res.Output = strings.TrimRight(res.Output, "\n") + fmt.Sprintf("\n[bsq] test command timed out after %s\n", timeout)
		} else if isNoGoPackagesOutput(res.Output) {
			res.Status = "NONE"
		} else if !checkRes.Passed {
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

// DefaultCheckMaxOutputBytes is the default maximum captured output per check (64 KiB).
const DefaultCheckMaxOutputBytes = 64 * 1024

// CheckRunOptions configures RunCheck and RunChecks.
type CheckRunOptions struct {
	Workdir        string
	Timeout        time.Duration // per-command timeout; defaults to DefaultTestTimeout(Workdir)
	Env            []string      // additional KEY=VAL env vars appended to os.Environ()
	MaxOutputBytes int           // max captured output bytes (tail-preserved); default 64 KiB
	FailFast       bool          // stop after first failing command in RunChecks
	Runner         func(ctx context.Context, workdir, cmdStr string, env []string) (output []byte, exitCode int, err error)
}

// CheckRunResult holds the structured outcome of a single check command.
type CheckRunResult struct {
	Command     string        `json:"command"`
	ExitCode    int           `json:"exit_code"`
	Duration    time.Duration `json:"duration"`
	DurationMs  int64         `json:"duration_ms"`
	TimedOut    bool          `json:"timed_out,omitempty"`
	BuildFailed bool          `json:"build_failed,omitempty"`
	Passed      bool          `json:"passed"`
	Summary     string        `json:"summary"`
	Output      string        `json:"output"`
	Truncated   bool          `json:"truncated,omitempty"`
	FailingPkgs string        `json:"failing_pkgs,omitempty"`
}

// RunCheck executes a single shell check command with timeout, process-group
// cleanup, tail-preserving output truncation, and structured failure metadata.
func RunCheck(ctx context.Context, cmdStr string, opts CheckRunOptions) CheckRunResult {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTestTimeout(opts.Workdir)
	}
	maxBytes := opts.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultCheckMaxOutputBytes
	}

	var fullEnv []string
	if len(opts.Env) > 0 {
		fullEnv = append(os.Environ(), opts.Env...)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	var raw []byte
	var exitCode int
	var runErr error

	if opts.Runner != nil {
		runnerEnv := fullEnv
		if runnerEnv == nil {
			runnerEnv = os.Environ()
		}
		raw, exitCode, runErr = opts.Runner(runCtx, opts.Workdir, cmdStr, runnerEnv)
	} else {
		raw, exitCode, runErr = runCheckShell(runCtx, opts.Workdir, cmdStr, fullEnv)
	}
	d := time.Since(start)

	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	if timedOut {
		exitCode = 124
	} else if runErr != nil && exitCode == 0 {
		exitCode = 1
	}

	outStr, truncated := truncateTailUTF8(raw, maxBytes)
	passed := !timedOut && exitCode == 0 && runErr == nil

	res := CheckRunResult{
		Command:    cmdStr,
		ExitCode:   exitCode,
		Duration:   d,
		DurationMs: d.Milliseconds(),
		TimedOut:   timedOut,
		Passed:     passed,
		Output:     outStr,
		Truncated:  truncated,
	}

	switch {
	case passed:
		res.Summary = fmt.Sprintf("PASS (%s)", d.Round(100*time.Millisecond))
	case timedOut:
		res.Summary = fmt.Sprintf("TIMEOUT (%s)", timeout)
	default:
		res.BuildFailed = IsBuildFailureOutput(outStr)
		res.FailingPkgs = summariseFailingPackages(outStr)
		if s := SummariseTestFailure(outStr); s != "" {
			res.Summary = s
		} else {
			res.Summary = "FAIL"
		}
	}
	return res
}

func runCheckShell(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error) {
	c := exec.Command("bash", "-lc", cmdStr)
	c.Dir = workdir
	if len(env) > 0 {
		c.Env = env
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf

	if err := c.Start(); err != nil {
		return nil, 1, err
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if c.Process != nil && c.Process.Pid > 0 {
				// Kill the entire process group so timed-out subshells do not leak orphans.
				_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
			}
		case <-done:
		}
	}()

	err := c.Wait()
	close(done)

	if err == nil {
		return buf.Bytes(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		if code < 0 {
			code = 1
		}
		return buf.Bytes(), code, err
	}
	return buf.Bytes(), 1, err
}

func truncateTailUTF8(raw []byte, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return string(raw), false
	}
	tail := raw[len(raw)-maxBytes:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return string(tail), true
}

// RunChecks executes commands sequentially and returns all results plus whether every check passed.
func RunChecks(ctx context.Context, commands []string, opts CheckRunOptions) ([]CheckRunResult, bool) {
	if len(commands) == 0 {
		return nil, true
	}
	results := make([]CheckRunResult, 0, len(commands))
	allPassed := true
	for _, cmdStr := range commands {
		res := RunCheck(ctx, cmdStr, opts)
		results = append(results, res)
		if !res.Passed {
			allPassed = false
			if opts.FailFast {
				break
			}
		}
		if ctx != nil && ctx.Err() != nil {
			break
		}
	}
	return results, allPassed
}

// DefaultMQChecks returns the default merge-queue verification commands for workdir.
func DefaultMQChecks(workdir string) []string {
	if _, err := os.Stat(filepath.Join(workdir, "go.mod")); err == nil && hasGoSourceFiles(workdir) {
		return []string{"go vet ./...", "go test -race -count=1 ./..."}
	}
	if cmd := DetectTestCommand(workdir, ""); cmd != "" {
		return []string{cmd}
	}
	return nil
}

// IsBuildFailureOutput reports whether check output indicates a compile or setup
// failure before test assertions could run.
func IsBuildFailureOutput(output string) bool {
	lower := strings.ToLower(output)
	markers := []string{
		"[build failed]",
		"[setup failed]",
		"cannot find package",
		"no required module provides package",
		"syntax error:",
		"undefined:",
		"compile error",
		"build constraints exclude all go files",
		"imported and not used:",
		"declared and not used",
		"does not implement ",
		"has no field or method ",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// SummariseTestFailure extracts a concise single-line failure summary from test output.
func SummariseTestFailure(output string) string {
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

func summariseTestFailure(output string) string {
	return SummariseTestFailure(output)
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
