package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

// DefaultCheckMaxOutputBytes is the default maximum captured output per check (64 KiB).
const DefaultCheckMaxOutputBytes = 64 * 1024

// CheckRunOptions configures RunCheck and RunChecks.
type CheckRunOptions struct {
	Workdir        string
	Timeout        time.Duration // per-command timeout; defaults to bsq.DefaultTestTimeout(Workdir)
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
		timeout = bsq.DefaultTestTimeout(opts.Workdir)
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
		res.FailingPkgs = bsq.SummariseFailingPackages(outStr)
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
	if _, err := os.Stat(filepath.Join(workdir, "go.mod")); err == nil && HasGoSourceFiles(workdir) {
		return []string{"go vet ./...", "go test -race -count=1 ./..."}
	}
	if cmd := bsq.DetectTestCommand(workdir, ""); cmd != "" {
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

// HasGoSourceFiles reports whether workdir contains any .go source files (skipping .git and vendor).
func HasGoSourceFiles(workdir string) bool {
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
