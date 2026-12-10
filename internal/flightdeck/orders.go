package flightdeck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

const (
	// OrderKindDepVulnSweep scans Go, Node, or Python dependencies for known vulnerabilities.
	OrderKindDepVulnSweep = "dep-vuln-sweep"
	// OrderKindRetroSummary generates a recent FlightDeck retrospective summary.
	OrderKindRetroSummary = "retro-summary"
	// OrderKindStaleWorktreeReap reaps orphaned detached worktrees and stale port leases.
	OrderKindStaleWorktreeReap = "stale-worktree-reap"
	// OrderKindCustom runs a custom tokenised command without shell invocation.
	OrderKindCustom = "custom"

	defaultOrderTimeout    = 2 * time.Minute
	defaultStaleWorktreeAge = 24 * time.Hour
	maxOrderOutputBytes    = 8 * 1024
)

// OrderSpec defines a declarative recurring maintenance order.
type OrderSpec struct {
	Name           string   `json:"name"`
	Kind           string   `json:"kind"`
	Interval       string   `json:"interval"`
	Enabled        *bool    `json:"enabled,omitempty"`
	Command        string   `json:"command,omitempty"`
	Args           []string `json:"args,omitempty"`
	Repos          []string `json:"repos,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// IsEnabled reports whether the order is enabled (defaults to true when Enabled is nil).
func (o OrderSpec) IsEnabled() bool {
	if o.Enabled == nil {
		return true
	}
	return *o.Enabled
}

// ParsedInterval parses o.Interval as a Go duration (defaulting to 24h when empty).
func (o OrderSpec) ParsedInterval() (time.Duration, error) {
	raw := strings.TrimSpace(o.Interval)
	if raw == "" {
		return 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid order interval %q: must be a positive Go duration", o.Interval)
	}
	return d, nil
}

// Timeout returns the configured execution timeout for the order.
func (o OrderSpec) Timeout() time.Duration {
	if o.TimeoutSeconds > 0 {
		return time.Duration(o.TimeoutSeconds) * time.Second
	}
	return defaultOrderTimeout
}

// DefaultOrderSpecs returns the 3 built-in maintenance order presets used when
// no orders.json file is present.
func DefaultOrderSpecs() []OrderSpec {
	return []OrderSpec{
		{
			Name:     "dep-vuln-sweep",
			Kind:     OrderKindDepVulnSweep,
			Interval: "24h",
		},
		{
			Name:     "retro-summary",
			Kind:     OrderKindRetroSummary,
			Interval: "24h",
		},
		{
			Name:     "stale-worktree-reap",
			Kind:     OrderKindStaleWorktreeReap,
			Interval: "6h",
		},
	}
}

// LoadOrders loads declarative maintenance orders from explicitFile (or
// ResolveOrdersFile). When no orders file exists on disk, it returns
// DefaultOrderSpecs() and fromDefault=true.
func LoadOrders(explicitFile, workdir string, getenv func(string) string) (specs []OrderSpec, path string, fromDefault bool, err error) {
	path = ResolveOrdersFile(explicitFile, workdir, getenv)
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) && strings.TrimSpace(explicitFile) == "" && strings.TrimSpace(resolveGetenv(getenv)(EnvOrdersFile)) == "" {
			return DefaultOrderSpecs(), path, true, nil
		}
		return nil, path, false, fmt.Errorf("read orders file %s: %w", path, readErr)
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, path, false, fmt.Errorf("orders file %s is empty", path)
	}

	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &specs); err != nil {
			return nil, path, false, fmt.Errorf("parse orders array %s: %w", path, err)
		}
	case '{':
		var wrapper struct {
			Orders []OrderSpec `json:"orders"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			return nil, path, false, fmt.Errorf("parse orders object %s: %w", path, err)
		}
		specs = wrapper.Orders
	default:
		return nil, path, false, fmt.Errorf("parse orders file %s: expected JSON array or object", path)
	}

	for i := range specs {
		if strings.TrimSpace(specs[i].Name) == "" {
			return nil, path, false, fmt.Errorf("order at index %d is missing name", i)
		}
		if strings.TrimSpace(specs[i].Kind) == "" {
			return nil, path, false, fmt.Errorf("order %q is missing kind", specs[i].Name)
		}
		if _, err := specs[i].ParsedInterval(); err != nil {
			return nil, path, false, fmt.Errorf("order %q: %w", specs[i].Name, err)
		}
	}
	return specs, path, false, nil
}

// LastOrderRun returns the most recent trigger or completion timestamp for orderName
// from ledgerHistory.
func LastOrderRun(orderName string, history []ledger.Envelope) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, env := range history {
		if env.Type != ledger.EventOrderTriggered && env.Type != ledger.EventOrderCompleted {
			continue
		}
		var payload ledger.OrderRunPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			continue
		}
		if payload.OrderName != orderName {
			continue
		}
		if !found || env.TS.After(latest) {
			latest = env.TS
			found = true
		}
	}
	return latest, found
}

// IsDue deterministically reports whether order is enabled and due to run at now
// based on the ledger history.
func IsDue(order OrderSpec, history []ledger.Envelope, now time.Time) bool {
	if !order.IsEnabled() {
		return false
	}
	interval, err := order.ParsedInterval()
	if err != nil {
		return false
	}
	last, ok := LastOrderRun(order.Name, history)
	if !ok {
		return true
	}
	return now.Sub(last) >= interval
}

// OrderRunResult captures the outcome of running a single OrderSpec.
type OrderRunResult struct {
	OrderName  string `json:"order_name"`
	Kind       string `json:"kind"`
	Repo       string `json:"repo,omitempty"`
	Status     string `json:"status"` // "ok" | "skipped" | "dry_run" | "error"
	Summary    string `json:"summary,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// OrdersRunOptions configures RunOrders.
type OrdersRunOptions struct {
	Workdir    string
	File       string
	Name       string
	All        bool
	DueOnly    bool
	DryRun     bool
	Session    string
	LedgerDir  string
	Getenv     func(string) string
	Now        func() time.Time
	LookPath   func(string) (string, error)
	RunCommand func(ctx context.Context, dir string, name string, args ...string) ([]byte, error)
	StaleAge   time.Duration
}

// OrderListEntry describes an order and its due state for `bsq orders list`.
type OrderListEntry struct {
	OrderSpec
	Due     bool       `json:"due"`
	LastRun *time.Time `json:"last_run,omitempty"`
}

// ListOrdersWithStatus loads orders and annotates each with its due status from the ledger.
func ListOrdersWithStatus(opts OrdersRunOptions) ([]OrderListEntry, string, bool, error) {
	getenv := resolveGetenv(opts.Getenv)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}

	specs, path, fromDefault, err := LoadOrders(opts.File, workdir, getenv)
	if err != nil {
		return nil, path, fromDefault, err
	}

	ledgerDir := strings.TrimSpace(opts.LedgerDir)
	if ledgerDir == "" {
		ledgerDir = ResolveLedgerDir(workdir)
	}
	history := readLedgerHistoryBestEffort(ledgerDir, nowFn)
	now := nowFn()

	entries := make([]OrderListEntry, 0, len(specs))
	for _, sp := range specs {
		entry := OrderListEntry{
			OrderSpec: sp,
			Due:       IsDue(sp, history, now),
		}
		if last, ok := LastOrderRun(sp.Name, history); ok {
			t := last
			entry.LastRun = &t
		}
		entries = append(entries, entry)
	}
	return entries, path, fromDefault, nil
}

// RunOrders executes matching maintenance orders and persists EventOrderTriggered
// and EventOrderCompleted records in the run ledger.
func RunOrders(ctx context.Context, opts OrdersRunOptions) ([]OrderRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	getenv := resolveGetenv(opts.Getenv)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	ledgerDir := strings.TrimSpace(opts.LedgerDir)
	if ledgerDir == "" {
		ledgerDir = ResolveLedgerDir(workdir)
	}

	specs, _, _, err := LoadOrders(opts.File, workdir, getenv)
	if err != nil {
		return nil, err
	}

	history := readLedgerHistoryBestEffort(ledgerDir, nowFn)
	now := nowFn()

	var selected []OrderSpec
	for _, sp := range specs {
		if strings.TrimSpace(opts.Name) != "" {
			if sp.Name == strings.TrimSpace(opts.Name) {
				selected = append(selected, sp)
			}
			continue
		}
		if opts.DueOnly {
			if IsDue(sp, history, now) {
				selected = append(selected, sp)
			}
			continue
		}
		if opts.All || sp.IsEnabled() {
			if sp.IsEnabled() {
				selected = append(selected, sp)
			}
		}
	}
	if strings.TrimSpace(opts.Name) != "" && len(selected) == 0 {
		return nil, fmt.Errorf("order %q not found", opts.Name)
	}

	repoLabel := ""
	if owner, repo, err := ResolveGitHubRepo(workdir); err == nil && owner != "" && repo != "" {
		repoLabel = owner + "/" + repo
	}

	results := make([]OrderRunResult, 0, len(selected))
	for _, sp := range selected {
		repo := repoLabel
		if len(sp.Repos) > 0 {
			repo = strings.Join(sp.Repos, ",")
		}
		if opts.DryRun {
			results = append(results, OrderRunResult{
				OrderName: sp.Name,
				Kind:      sp.Kind,
				Repo:      repo,
				Status:    "dry_run",
				Summary:   fmt.Sprintf("would run %s (%s)", sp.Name, sp.Kind),
			})
			continue
		}

		appendOrderLedgerEvent(ledgerDir, opts.Session, ledger.EventOrderTriggered, ledger.OrderRunPayload{
			OrderName: sp.Name,
			Kind:      sp.Kind,
			Repo:      repo,
			Status:    "running",
		}, nowFn)

		start := nowFn()
		orderCtx, cancel := context.WithTimeout(ctx, sp.Timeout())
		status, summary, runErr := executeOrder(orderCtx, sp, workdir, getenv, opts)
		cancel()
		durMs := nowFn().Sub(start).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}

		res := OrderRunResult{
			OrderName:  sp.Name,
			Kind:       sp.Kind,
			Repo:       repo,
			Status:     status,
			Summary:    truncateOrderSummary(summary),
			DurationMs: durMs,
		}
		if runErr != nil {
			res.Status = "error"
			res.Error = runErr.Error()
		}

		appendOrderLedgerEvent(ledgerDir, opts.Session, ledger.EventOrderCompleted, ledger.OrderRunPayload{
			OrderName:  res.OrderName,
			Kind:       res.Kind,
			Repo:       res.Repo,
			Status:     res.Status,
			Summary:    res.Summary,
			DurationMs: res.DurationMs,
			Error:      res.Error,
		}, nowFn)

		results = append(results, res)
	}
	return results, nil
}

func executeOrder(ctx context.Context, sp OrderSpec, workdir string, getenv func(string) string, opts OrdersRunOptions) (status, summary string, err error) {
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	runCmd := opts.RunCommand
	if runCmd == nil {
		runCmd = func(c context.Context, dir, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(c, name, args...)
			if dir != "" {
				cmd.Dir = dir
			}
			return cmd.CombinedOutput()
		}
	}

	switch sp.Kind {
	case OrderKindDepVulnSweep:
		return runDepVulnSweep(ctx, workdir, lookPath, runCmd)
	case OrderKindRetroSummary:
		return runRetroSummaryOrder(workdir, getenv)
	case OrderKindStaleWorktreeReap:
		staleAge := opts.StaleAge
		if staleAge <= 0 {
			staleAge = defaultStaleWorktreeAge
		}
		nowFn := opts.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		return runStaleWorktreeReap(workdir, getenv, nowFn(), staleAge, runCmd)
	case OrderKindCustom:
		return runCustomOrder(ctx, sp, workdir, runCmd)
	default:
		return "error", "", fmt.Errorf("unsupported order kind %q", sp.Kind)
	}
}

func runDepVulnSweep(
	ctx context.Context,
	workdir string,
	lookPath func(string) (string, error),
	runCmd func(context.Context, string, string, ...string) ([]byte, error),
) (string, string, error) {
	var summaries []string

	if fileExists(filepath.Join(workdir, "go.mod")) {
		if _, err := lookPath("govulncheck"); err == nil {
			out, runErr := runCmd(ctx, workdir, "govulncheck", "./...")
			if runErr != nil {
				return "error", string(out), fmt.Errorf("govulncheck: %w", runErr)
			}
			summaries = append(summaries, "go: govulncheck clean")
		} else if _, err := lookPath("go"); err == nil {
			out, runErr := runCmd(ctx, workdir, "go", "list", "-m", "all")
			if runErr != nil {
				return "error", string(out), fmt.Errorf("go list -m all: %w", runErr)
			}
			lines := nonEmptyLineCount(string(out))
			summaries = append(summaries, fmt.Sprintf("go: govulncheck absent; inventoried %d modules", lines))
		} else {
			summaries = append(summaries, "go: toolchain absent, skipped")
		}
	}

	if fileExists(filepath.Join(workdir, "package.json")) {
		if _, err := lookPath("npm"); err == nil {
			out, runErr := runCmd(ctx, workdir, "npm", "audit", "--json")
			if runErr != nil {
				summaries = append(summaries, fmt.Sprintf("node: npm audit reported findings (%v)", runErr))
			} else {
				_ = out
				summaries = append(summaries, "node: npm audit clean")
			}
		} else {
			summaries = append(summaries, "node: npm absent, skipped")
		}
	}

	if fileExists(filepath.Join(workdir, "requirements.txt")) || fileExists(filepath.Join(workdir, "pyproject.toml")) {
		if _, err := lookPath("pip-audit"); err == nil {
			out, runErr := runCmd(ctx, workdir, "pip-audit")
			if runErr != nil {
				summaries = append(summaries, fmt.Sprintf("python: pip-audit reported findings (%v)", runErr))
			} else {
				_ = out
				summaries = append(summaries, "python: pip-audit clean")
			}
		} else {
			summaries = append(summaries, "python: pip-audit absent, skipped")
		}
	}

	if len(summaries) == 0 {
		return "skipped", "no supported dependency manifests detected", nil
	}
	return "ok", strings.Join(summaries, "; "), nil
}

func runRetroSummaryOrder(workdir string, getenv func(string) string) (string, string, error) {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	swarms, err := CollectRetroWithOptions(brainDir, RetroOptions{
		Last:    3,
		Workdir: workdir,
	})
	if err != nil {
		return "skipped", fmt.Sprintf("retro unavailable: %v", err), nil
	}
	if len(swarms) == 0 {
		return "ok", "no recent swarms found for repo", nil
	}
	rendered := RenderRetroWithOptions(swarms, RetroRenderOptions{})
	return "ok", rendered, nil
}

func runStaleWorktreeReap(
	workdir string,
	getenv func(string) string,
	now time.Time,
	staleAge time.Duration,
	runCmd func(context.Context, string, string, ...string) ([]byte, error),
) (string, string, error) {
	wtRoot := StateWorktreesDir(getenv)
	entries, err := os.ReadDir(wtRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "ok", "no worktrees directory present", nil
		}
		return "error", "", fmt.Errorf("read worktrees dir %s: %w", wtRoot, err)
	}

	absWorkdir, _ := filepath.Abs(workdir)
	reaped := 0
	kept := 0

	// Build a set of active port-lease worktree paths so we never reap active ones.
	activeLeasePaths := make(map[string]bool)
	if leases, lErr := ListPortLeases(PortLeaseOptions{Getenv: getenv}); lErr == nil {
		for _, l := range leases {
			if l.WorktreePath != "" {
				if abs, aErr := filepath.Abs(l.WorktreePath); aErr == nil {
					activeLeasePaths[abs] = true
				}
			}
		}
	}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		candidate := filepath.Join(wtRoot, ent.Name())
		absCandidate, _ := filepath.Abs(candidate)
		if absCandidate == absWorkdir || activeLeasePaths[absCandidate] {
			kept++
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			kept++
			continue
		}
		if now.Sub(info.ModTime()) < staleAge {
			kept++
			continue
		}
		if runCmd != nil {
			_, _ = runCmd(context.Background(), workdir, "git", "worktree", "remove", "--force", candidate)
		}
		if rmErr := os.RemoveAll(candidate); rmErr == nil {
			reaped++
		} else {
			kept++
		}
	}

	return "ok", fmt.Sprintf("reaped %d stale worktrees, kept %d", reaped, kept), nil
}

func runCustomOrder(
	ctx context.Context,
	sp OrderSpec,
	workdir string,
	runCmd func(context.Context, string, string, ...string) ([]byte, error),
) (string, string, error) {
	bin, args, err := resolveCustomOrderCommand(sp)
	if err != nil {
		return "error", "", err
	}
	out, runErr := runCmd(ctx, workdir, bin, args...)
	if runErr != nil {
		return "error", string(out), fmt.Errorf("custom command %s: %w", bin, runErr)
	}
	return "ok", strings.TrimSpace(string(out)), nil
}

// resolveCustomOrderCommand parses a custom order's Command/Args safely without
// invoking a shell (`sh -c`), rejecting shell pipelines, redirections, and subshells.
func resolveCustomOrderCommand(sp OrderSpec) (string, []string, error) {
	cmdStr := strings.TrimSpace(sp.Command)
	if len(sp.Args) > 0 {
		if cmdStr == "" {
			return "", nil, errors.New("custom order requires command when args are provided")
		}
		if strings.ContainsAny(cmdStr, " \t\r\n;|&$`<>") {
			return "", nil, fmt.Errorf("custom order command %q must be a single executable when args are set", cmdStr)
		}
		return cmdStr, append([]string(nil), sp.Args...), nil
	}
	if cmdStr == "" {
		return "", nil, errors.New("custom order requires command")
	}
	prog, err := LexShell(cmdStr)
	if err != nil {
		return "", nil, fmt.Errorf("parse custom order command: %w", err)
	}
	if prog.Opaque || len(prog.Commands) != 1 {
		return "", nil, errors.New("custom order command must be a single simple command without pipes or subshells")
	}
	sc := prog.Commands[0]
	if sc.Opaque || len(sc.Subshells) > 0 || len(sc.Redirections) > 0 || len(sc.Args) == 0 {
		return "", nil, errors.New("custom order command must not use shell redirections or subshells")
	}
	return sc.Args[0], sc.Args[1:], nil
}

func readLedgerHistoryBestEffort(ledgerDir string, nowFn func() time.Time) []ledger.Envelope {
	if _, err := os.Stat(filepath.Join(ledgerDir, "ledger.jsonl")); err != nil {
		return nil
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir:                ledgerDir,
		DisableAutoCompact: true,
		Now:                nowFn,
	})
	if err != nil {
		return nil
	}
	defer func() { _ = store.Close() }()
	envs, _, err := store.ReadAll()
	if err != nil {
		return nil
	}
	return envs
}

func appendOrderLedgerEvent(ledgerDir, session string, typ ledger.EventType, payload ledger.OrderRunPayload, nowFn func() time.Time) {
	store, _, err := ledger.Open(ledger.Options{
		Dir:                ledgerDir,
		Fsync:              ledger.FsyncCritical,
		DisableAutoCompact: true,
		Now:                nowFn,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    typ,
		Session: session,
		Pane:    "orders",
		TaskID:  payload.OrderName,
		Payload: raw,
	})
}

func truncateOrderSummary(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxOrderOutputBytes {
		return s
	}
	return s[:maxOrderOutputBytes] + "... (truncated)"
}

func nonEmptyLineCount(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// SortOrderSpecsByName sorts orders deterministically by name.
func SortOrderSpecsByName(specs []OrderSpec) {
	sort.Slice(specs, func(i, j int) bool {
		return specs[i].Name < specs[j].Name
	})
}
