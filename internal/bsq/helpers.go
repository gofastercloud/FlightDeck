package bsq

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// WatchVerifyRequest carries the PR verification inputs passed from Watch to a
// WatchVerifier (typically backed by gate.RunVerifyAndLand) without creating a
// bsq -> gate import cycle.
type WatchVerifyRequest struct {
	Workdir     string
	PRNumber    int
	TaskID      string
	MergePolicy MergePolicy
	DryRun      bool
	Session     string
	Getenv      func(string) string
	Now         func() time.Time
}

// WatchVerifyReceipt carries the PR verification outcome back to Watch.
type WatchVerifyReceipt struct {
	PR             int
	HeadSHA        string
	Status         string
	CriticVerdict  string
	CIStatus       string
	Bounces        int
	Merged         bool
	EscalationCard string
}

// DetectRepos resolves repos from args -> BSQ_REPOS (fallback AGY_REPOS) -> `gh repo view`.
func DetectRepos(args []string) []string {
	if len(args) > 0 {
		return args
	}
	for _, key := range []string{"BSQ_REPOS", "AGY_REPOS"} {
		if env := LookupEnv(nil, key); env != "" {
			return strings.Fields(env)
		}
	}
	if out, err := gh.RunGHOutput(context.Background(), gh.GHExecOptions{}, "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"); err == nil {
		if r := strings.TrimSpace(string(out)); r != "" {
			return []string{r}
		}
	}
	if owner, repo, err := ResolveGitHubRepo(""); err == nil {
		return []string{owner + "/" + repo}
	}
	return nil
}

// DetectProjectRepos discovers repositories across all tagged FlightDeck
// sessions in project via DiscoverFleet, merges them with any explicit repos,
// deduplicates, and returns them sorted.
func DetectProjectRepos(project string, explicit []string, opts FleetOptions) []string {
	seen := make(map[string]struct{})
	add := func(r string) {
		if r = strings.TrimSpace(r); r != "" {
			seen[r] = struct{}{}
		}
	}
	for _, r := range explicit {
		add(r)
	}
	if p := strings.TrimSpace(project); p != "" {
		opts.Project = p
		for _, s := range DiscoverFleet(opts).Sessions {
			for _, r := range s.Repos {
				add(r)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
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

// BestLabelRank finds the lowest-rank matching label in labels using ranks and canonical maps.
func BestLabelRank(labels []gh.IssueLabel, ranks map[string]int, canonical map[string]string, normalize func(string) string) (int, string) {
	bestRank, bestLabel := len(ranks), ""
	for _, l := range labels {
		key := normalize(strings.TrimSpace(l.Name))
		if r, ok := ranks[key]; ok && r < bestRank {
			bestRank = r
			bestLabel = canonical[key]
			if r == 0 {
				return 0, bestLabel
			}
		}
	}
	return bestRank, bestLabel
}

var (
	priorityRanks = map[string]int{"P0": 0, "P1": 1, "P2": 2}
	priorityCanon = map[string]string{"P0": "P0", "P1": "P1", "P2": "P2"}
)

// IssuePriorityRank returns the priority sort rank (0=P0, 1=P1, 2=P2, 3=unlabelled) and canonical label.
func IssuePriorityRank(item gh.IssueItem) (int, string) {
	return BestLabelRank(item.Labels, priorityRanks, priorityCanon, strings.ToUpper)
}

// ValidateReviewBounds checks normalised floating-layer bounds [x, y, w, h] within [0, 1].
func ValidateReviewBounds(b [4]float64) error {
	x, y, w, h := b[0], b[1], b[2], b[3]
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > 1.0+1e-9 || y+h > 1.0+1e-9 {
		return fmt.Errorf("invalid review bounds %v: x,y >= 0, w,h > 0, and x+w, y+h <= 1.0", b)
	}
	return nil
}

// ShellQuotePosix quotes s safely for POSIX shells.
func ShellQuotePosix(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// DetectTestCommand picks the right test command for workdir.
// Precedence: explicit override -> bsq.env (.bsq.env) ->
// scripts/test.sh -> Makefile (test:) -> go.mod -> pytest -> package.json.
func DetectTestCommand(workdir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	if envCmd := ReadRepoEnvKey(workdir, "BSQ_TEST_CMD"); envCmd != "" {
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

// DefaultTestTimeout resolves the per-run timeout for workdir.
// Precedence: BSQ_TEST_TIMEOUT env var -> bsq.env (.bsq.env) -> 5m on linux/arm64 -> 3m default.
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

// FirstNonEmpty returns the first non-empty trimmed string in vals.
func FirstNonEmpty(vals ...string) string { return firstNonEmpty(vals...) }

// ResolveSelfBin resolves the path to the current bsq binary.
func ResolveSelfBin(explicit string) string { return resolveSelfBin(explicit) }

// ResolveAbsWorkdir resolves workdir to an absolute path, defaulting to os.Getwd.
func ResolveAbsWorkdir(explicit string) string { return resolveAbsWorkdir(explicit) }

// ShellSingleQuote single-quotes val safely for POSIX shells.
func ShellSingleQuote(val string) string { return shellSingleQuote(val) }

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

// ResolveGetenv returns getenv if non-nil, else os.Getenv.
func ResolveGetenv(getenv func(string) string) func(string) string { return resolveGetenv(getenv) }

// WriteSessionMetaToDir writes SessionMeta into dir/meta.json.
func WriteSessionMetaToDir(dir string, meta SessionMeta) error {
	return writeSessionMetaToDir(dir, meta)
}

// EnvBSQFile is the worktree-local port-lease environment file name.
const EnvBSQFile = envBSQFile

// ReadFleetMessagesInDir reads fleet board messages for project in boardsDir.
func ReadFleetMessagesInDir(boardsDir, project string, sinceSeq int64, toFilter string) ([]FleetBoardMessage, error) {
	return readFleetMessagesInDir(boardsDir, project, sinceSeq, toFilter)
}

// ReadUnreadFleetMessagesInDir reads unread fleet board messages for session in boardsDir.
func ReadUnreadFleetMessagesInDir(boardsDir, project, session string, markRead bool) ([]FleetBoardMessage, error) {
	return readUnreadFleetMessagesInDir(boardsDir, project, session, markRead)
}

// WriteFleetCursor persists the fleet board read cursor to cursorPath.
func WriteFleetCursor(cursorPath string, seq int64) error {
	return writeFleetCursor(cursorPath, seq)
}

// AppendFleetMessageInDir appends a fleet board message in boardsDir.
func AppendFleetMessageInDir(boardsDir, project, from, to, text string) (FleetBoardMessage, error) {
	return appendFleetMessageInDir(boardsDir, project, from, to, text)
}
