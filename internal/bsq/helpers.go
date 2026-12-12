package bsq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// EnvBSQFile is the worktree-local port-lease environment file name.
const EnvBSQFile = ".env.bsq"

// CheckStatus represents the outcome of a single diagnostic check.
type CheckStatus string

const (
	CheckPass CheckStatus = "PASS"
	CheckWarn CheckStatus = "WARN"
	CheckFail CheckStatus = "FAIL"
)

// CheckResult holds the result of one diagnostic check.
type CheckResult struct {
	Name   string
	Status CheckStatus
	Detail string
}

// DeduplicateRepoList trims and deduplicates a list of repository names while preserving order.
func DeduplicateRepoList(repos []string) []string {
	seen := make(map[string]struct{}, len(repos))
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		if r = strings.TrimSpace(r); r != "" {
			if _, ok := seen[r]; !ok {
				seen[r] = struct{}{}
				out = append(out, r)
			}
		}
	}
	return out
}

// CountWorktreesAndBranches returns the current number of git worktrees and local branches in repoDir.
func CountWorktreesAndBranches(repoDir string) (int, int, error) {
	dir := strings.TrimSpace(repoDir)
	if dir == "" {
		return 0, 0, errors.New("repoDir is required")
	}
	wtOut, err := RunGitOutput(context.Background(), dir, "worktree", "list", "--porcelain")
	if err != nil {
		return 0, 0, fmt.Errorf("git worktree list --porcelain: %w", err)
	}
	wtCount := 0
	for _, line := range strings.Split(wtOut, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "worktree ") {
			wtCount++
		}
	}
	out, err := RunGitOutput(context.Background(), dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return 0, 0, fmt.Errorf("git for-each-ref refs/heads: %w", err)
	}
	branchCount := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			branchCount++
		}
	}
	return wtCount, branchCount, nil
}

// ValidateReviewBounds checks normalised floating-layer bounds [x, y, w, h] within [0, 1].
func ValidateReviewBounds(b [4]float64) error {
	if b[0] < 0 || b[1] < 0 || b[2] <= 0 || b[3] <= 0 || b[0]+b[2] > 1.0+1e-9 || b[1]+b[3] > 1.0+1e-9 {
		return fmt.Errorf("invalid review bounds %v: x,y >= 0, w,h > 0, and x+w, y+h <= 1.0", b)
	}
	return nil
}

// ShellQuotePosix quotes s safely for POSIX shells.
func ShellQuotePosix(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// ShellSingleQuote single-quotes val safely for POSIX shells.
func ShellSingleQuote(val string) string { return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'" }

// DetectTestCommand picks the right test command for workdir.
func DetectTestCommand(workdir, override string) string {
	if t := strings.TrimSpace(override); t != "" {
		return t
	}
	if envCmd := ReadRepoEnvKey(workdir, "BSQ_TEST_CMD"); envCmd != "" {
		return envCmd
	}
	if info, err := os.Stat(filepath.Join(workdir, "scripts/test.sh")); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return "./scripts/test.sh"
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "Makefile")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "test:") {
				return "make test"
			}
		}
	}
	exists := func(rel string) bool { _, err := os.Stat(filepath.Join(workdir, rel)); return err == nil }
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

// DefaultTestTimeout resolves the per-run timeout for workdir.
func DefaultTestTimeout(workdir string) time.Duration {
	return DefaultTestTimeoutFor(runtime.GOOS, runtime.GOARCH, workdir, os.Getenv)
}

// DefaultTestTimeoutFor resolves the per-run test timeout for a given OS/arch and env lookup.
func DefaultTestTimeoutFor(goos, goarch, workdir string, getenv func(string) string) time.Duration {
	fallback := DefaultTestTimeoutDefault
	if goos == "linux" && goarch == "arm64" {
		fallback = DefaultTestTimeoutARM64
	}
	return ResolveDurationConfig(nil, workdir, EnvTestTimeout, fallback, false, getenv)
}

// SummariseFailingPackages extracts a concise failing package/test hint from test output.
func SummariseFailingPackages(output string) string {
	var pkgs []string
	seen := make(map[string]bool)
	var firstTest string
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if firstTest == "" && strings.HasPrefix(line, "--- FAIL:") {
			if fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "--- FAIL:"))); len(fields) > 0 {
				firstTest = fields[0]
			}
			continue
		}
		var target string
		if strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "FAIL ") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "FAIL" {
				target = fields[1]
			}
		} else if strings.HasPrefix(line, "FAILED ") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "FAILED" {
				target, _, _ = strings.Cut(fields[1], "::")
			}
		}
		if target == "" || strings.HasPrefix(target, "[") {
			continue
		}
		target = strings.TrimPrefix(strings.TrimSpace(target), "./")
		if parts := strings.Split(target, "/"); len(parts) > 2 {
			target = strings.Join(parts[len(parts)-2:], "/")
		}
		if target != "" && !seen[target] {
			seen[target] = true
			pkgs = append(pkgs, target)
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

// AppendGateLedgerEventBestEffort appends a best-effort ledger event without failing the caller.
func AppendGateLedgerEventBestEffort(workdir, ledgerDir string, mkdirPerm os.FileMode, requireExistingOrSession bool, getenv func(string) string, nowFn func() time.Time, evType ledger.EventType, session, pane, taskID string, payload any) {
	if ledgerDir == "" {
		if strings.TrimSpace(workdir) == "" {
			return
		}
		ledgerDir = ResolveLedgerDir(workdir)
	}
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if (requireExistingOrSession && strings.TrimSpace(session) == "") || os.MkdirAll(ledgerDir, mkdirPerm) != nil {
			return
		}
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        ledger.ParseFsyncPolicy(ResolveStringConfig("", workdir, EnvLedgerFsync, DefaultLedgerFsync, getenv)),
		CompactEvery: int(ResolveInt64Config(0, workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv)),
		Now:          nowFn,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{Type: evType, Session: session, Pane: pane, TaskID: taskID, Payload: rawPayload})
}

// RunGitOutput runs a git subcommand in workdir and returns stdout or a contextual error.
func RunGitOutput(ctx context.Context, workdir string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// ResolveSelfBin resolves the path to the current bsq binary.
func ResolveSelfBin(explicit string) string {
	if selfBin := strings.TrimSpace(explicit); selfBin != "" {
		return selfBin
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "bsq"
}

// ResolveAbsWorkdir resolves workdir to an absolute path, defaulting to os.Getwd.
func ResolveAbsWorkdir(explicit string) string {
	workdir := strings.TrimSpace(explicit)
	if workdir == "" {
		if cwd, err := os.Getwd(); err == nil {
			return cwd
		}
		return "."
	}
	if abs, err := filepath.Abs(workdir); err == nil {
		return abs
	}
	return workdir
}

// SanitiseToken replaces non-alphanumeric characters (except '-' and '_') with '-'.
func SanitiseToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}

// EnterRawStty puts f into raw terminal mode via stty and returns a restore func (or nil).
func EnterRawStty(f *os.File) func() {
	if f == nil {
		return nil
	}
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = f
	var saved bytes.Buffer
	saveCmd.Stdout = &saved
	if err := saveCmd.Run(); err != nil {
		return nil
	}
	state := strings.TrimSpace(saved.String())
	if state == "" {
		return nil
	}
	rawCmd := exec.Command("stty", "-icanon", "-echo", "-isig", "min", "1", "time", "0")
	rawCmd.Stdin = f
	if err := rawCmd.Run(); err != nil {
		return nil
	}
	return func() {
		restCmd := exec.Command("stty", state)
		restCmd.Stdin = f
		_ = restCmd.Run()
	}
}
