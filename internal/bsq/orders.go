package bsq

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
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
	// OrderKindAcorn runs an Acorn-bound declarative order.
	OrderKindAcorn = "acorn"
	// OrderKindTriage runs a strictly read-only PM triage scan over configured repos.
	OrderKindTriage = "triage"

	// OrderApprovalAuto indicates the order executes and publishes autonomously.
	OrderApprovalAuto = "auto"
	// OrderApprovalPWAFaceID indicates the order produces a draft awaiting PWA Face ID sign-off.
	OrderApprovalPWAFaceID = "pwa-faceid"

	ordersHistoryFileName   = "orders-history.jsonl"
	defaultOrderTimeout     = 2 * time.Minute
	defaultStaleWorktreeAge = 24 * time.Hour
	maxOrderOutputBytes     = 8 * 1024
)

var githubSlugRegexp = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// OrderSpec defines a declarative recurring maintenance or Acorn-bound order.
type OrderSpec struct {
	Name               string   `json:"name"`
	Kind               string   `json:"kind"`
	Interval           string   `json:"interval,omitempty"`
	Cron               string   `json:"cron,omitempty"`
	Timezone           string   `json:"timezone,omitempty"`
	Enabled            *bool    `json:"enabled,omitempty"`
	Command            string   `json:"command,omitempty"`
	Args               []string `json:"args,omitempty"`
	Repos              []string `json:"repos,omitempty"`
	Acorn              string   `json:"acorn,omitempty"`
	Sources            []string `json:"sources,omitempty"`
	Approval           string   `json:"approval,omitempty"` // "" | "auto" | "pwa-faceid"
	DedupWindowSeconds int      `json:"dedup_window_seconds,omitempty"`
	TimeoutSeconds     int      `json:"timeout_seconds,omitempty"`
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

// ParsedCron parses o.Cron and resolves o.Timezone (defaulting to UTC).
// Returns (nil, time.UTC, nil) when o.Cron is empty.
func (o OrderSpec) ParsedCron() (*CronSchedule, *time.Location, error) {
	loc, err := ResolveCronLocation(o.Timezone)
	if err != nil {
		return nil, nil, err
	}
	raw := strings.TrimSpace(o.Cron)
	if raw == "" {
		return nil, loc, nil
	}
	sched, err := ParseCron(raw)
	if err != nil {
		return nil, nil, err
	}
	return sched, loc, nil
}

// DedupWindow returns the configured idempotent deduplication window.
func (o OrderSpec) DedupWindow() time.Duration {
	if o.DedupWindowSeconds > 0 {
		return time.Duration(o.DedupWindowSeconds) * time.Second
	}
	return 0
}

// Timeout returns the configured execution timeout for the order.
func (o OrderSpec) Timeout() time.Duration {
	if o.TimeoutSeconds > 0 {
		return time.Duration(o.TimeoutSeconds) * time.Second
	}
	return defaultOrderTimeout
}

// Validate normalises defaults (e.g. Kind = "acorn" when Acorn is set) and
// validates schedule, timezone, approval mode, and sources.
func (o *OrderSpec) Validate() error {
	if strings.TrimSpace(o.Name) == "" {
		return errors.New("order is missing name")
	}
	if strings.TrimSpace(o.Acorn) != "" && strings.TrimSpace(o.Kind) == "" {
		o.Kind = OrderKindAcorn
	}
	if strings.TrimSpace(o.Kind) == "" {
		return fmt.Errorf("order %q is missing kind", o.Name)
	}
	hasCron := strings.TrimSpace(o.Cron) != ""
	hasInterval := strings.TrimSpace(o.Interval) != ""
	if hasCron && hasInterval {
		return fmt.Errorf("order %q: cannot specify both cron and interval", o.Name)
	}
	if hasCron {
		if _, _, err := o.ParsedCron(); err != nil {
			return fmt.Errorf("order %q: %w", o.Name, err)
		}
	} else {
		if _, err := o.ParsedInterval(); err != nil {
			return fmt.Errorf("order %q: %w", o.Name, err)
		}
		if strings.TrimSpace(o.Timezone) != "" {
			if _, err := ResolveCronLocation(o.Timezone); err != nil {
				return fmt.Errorf("order %q: %w", o.Name, err)
			}
		}
	}
	switch strings.TrimSpace(o.Approval) {
	case "", OrderApprovalAuto, OrderApprovalPWAFaceID:
	default:
		return fmt.Errorf("order %q: invalid approval mode %q (expected auto or pwa-faceid)", o.Name, o.Approval)
	}
	if o.DedupWindowSeconds < 0 {
		return fmt.Errorf("order %q: dedup_window_seconds must be non-negative", o.Name)
	}
	if o.Kind == OrderKindAcorn && strings.TrimSpace(o.Acorn) == "" {
		return fmt.Errorf("order %q: kind %q requires acorn name", o.Name, OrderKindAcorn)
	}
	for _, src := range o.Sources {
		if err := validateOrderSource(src); err != nil {
			return fmt.Errorf("order %q: %w", o.Name, err)
		}
	}
	return nil
}

func validateOrderSource(raw string) error {
	if containsControlChars(raw) {
		return fmt.Errorf("source %q contains control characters", raw)
	}
	src := strings.TrimSpace(raw)
	if src == "" {
		return errors.New("source entry must not be empty")
	}
	if strings.Contains(src, "://") || strings.HasPrefix(strings.ToLower(src), "javascript:") {
		u, err := url.Parse(src)
		if err != nil {
			return fmt.Errorf("invalid source URL %q: %w", src, err)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("unsupported source URL scheme %q (must be http or https)", u.Scheme)
		}
		host := strings.TrimSpace(u.Hostname())
		if host == "" {
			return fmt.Errorf("source URL %q is missing host", src)
		}
		if isPrivateOrMetadataHost(host) {
			return fmt.Errorf("source URL %q targets a disallowed private or metadata host", src)
		}
		return nil
	}
	if strings.Contains(src, "..") || !githubSlugRegexp.MatchString(src) {
		return fmt.Errorf("invalid source %q: must be an http(s) URL or owner/repo slug", src)
	}
	return nil
}

func containsControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isPrivateOrMetadataHost(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" ||
		strings.HasSuffix(lower, ".localhost") ||
		lower == "metadata" ||
		lower == "metadata.google.internal" ||
		strings.HasSuffix(lower, ".internal") ||
		strings.HasSuffix(lower, ".local") {
		return true
	}
	if addr, err := netip.ParseAddr(lower); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() ||
			addr.IsPrivate() ||
			addr.IsLinkLocalUnicast() ||
			addr.IsLinkLocalMulticast() ||
			addr.IsUnspecified() ||
			addr.IsMulticast()
	}
	if ip := net.ParseIP(lower); ip != nil {
		return ip.IsLoopback() ||
			ip.IsPrivate() ||
			ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() ||
			ip.IsUnspecified() ||
			ip.IsMulticast()
	}
	return false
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
		if err := specs[i].Validate(); err != nil {
			return nil, path, false, err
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
// based on the ledger history and idempotent dedup window.
func IsDue(order OrderSpec, history []ledger.Envelope, now time.Time) bool {
	if !order.IsEnabled() {
		return false
	}
	last, hasLast := LastOrderRun(order.Name, history)
	if hasLast {
		if dedup := order.DedupWindow(); dedup > 0 && now.Sub(last) < dedup {
			return false
		}
	}

	if strings.TrimSpace(order.Cron) != "" {
		sched, loc, err := order.ParsedCron()
		if err != nil || sched == nil {
			return false
		}
		slot := sched.MostRecentSlot(now, loc)
		if slot.IsZero() {
			return false
		}
		if !hasLast {
			return true
		}
		return last.Before(slot)
	}

	interval, err := order.ParsedInterval()
	if err != nil {
		return false
	}
	if !hasLast {
		return true
	}
	return now.Sub(last) >= interval
}

// NextOrderRun computes the next scheduled run time for order at or after now.
func NextOrderRun(order OrderSpec, last *time.Time, now time.Time) *time.Time {
	if !order.IsEnabled() {
		return nil
	}
	if strings.TrimSpace(order.Cron) != "" {
		sched, loc, err := order.ParsedCron()
		if err != nil || sched == nil {
			return nil
		}
		next := sched.Next(now, loc)
		if next.IsZero() {
			return nil
		}
		return &next
	}
	interval, err := order.ParsedInterval()
	if err != nil {
		return nil
	}
	if last == nil {
		t := now
		return &t
	}
	t := last.Add(interval)
	return &t
}

// OrderRunResult captures the outcome of running a single OrderSpec.
type OrderRunResult struct {
	OrderName  string     `json:"order_name"`
	Kind       string     `json:"kind"`
	Acorn      string     `json:"acorn,omitempty"`
	Repo       string     `json:"repo,omitempty"`
	Status     string     `json:"status"` // "ok" | "skipped" | "dry_run" | "draft_pending_approval" | "error"
	Approval   string     `json:"approval,omitempty"`
	SlotAt     *time.Time `json:"slot_at,omitempty"`
	Summary    string     `json:"summary,omitempty"`
	DurationMs int64      `json:"duration_ms"`
	Error      string     `json:"error,omitempty"`
}

// OrderRunRecord captures a persistent entry in orders-history.jsonl.
type OrderRunRecord struct {
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Acorn      string     `json:"acorn,omitempty"`
	SlotAt     *time.Time `json:"slot_at,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt time.Time  `json:"finished_at"`
	Status     string     `json:"status"`
	Approval   string     `json:"approval,omitempty"`
	Summary    string     `json:"summary,omitempty"`
	DryRun     bool       `json:"dry_run,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// AcornOrderRunRequest passes resolved Acorn context to an Acorn order runner.
type AcornOrderRunRequest struct {
	Order   OrderSpec
	Acorn   *acorn.Acorn
	Workdir string
	Sources []string
	DryRun  bool
	SlotAt  *time.Time
}

// OrdersRunOptions configures RunOrders.
type OrdersRunOptions struct {
	Workdir       string
	File          string
	Name          string
	All           bool
	DueOnly       bool
	DryRun        bool
	Session       string
	LedgerDir     string
	ApprovalsDir  string
	OrgPackDir    string
	Getenv        func(string) string
	Now           func() time.Time
	LookPath      func(string) (string, error)
	RunCommand    func(ctx context.Context, dir string, name string, args ...string) ([]byte, error)
	RunAcorn      func(ctx context.Context, req AcornOrderRunRequest) (status, summary string, err error)
	StaleAge      time.Duration
	TriggerRepo   string
	TriggerNumber int
	TriggerLabel  string
	TriggerPR     *GHPullRequest
	Timeline      TimelineLister
	TrustedActors []string
}

// OrderListEntry describes an order and its due state for `bsq orders list`.
type OrderListEntry struct {
	OrderSpec
	Due       bool       `json:"due"`
	LastRun   *time.Time `json:"last_run,omitempty"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	NextRunAt *time.Time `json:"next_run_at,omitempty"`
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
		var lastPtr *time.Time
		if last, ok := LastOrderRun(sp.Name, history); ok {
			t := last
			lastPtr = &t
		}
		entry := OrderListEntry{
			OrderSpec: sp,
			Due:       IsDue(sp, history, now),
			LastRun:   lastPtr,
			LastRunAt: lastPtr,
			NextRunAt: NextOrderRun(sp, lastPtr, now),
		}
		entries = append(entries, entry)
	}
	return entries, path, fromDefault, nil
}

// RunOrders executes matching maintenance orders and persists EventOrderTriggered
// and EventOrderCompleted records in the run ledger and orders-history.jsonl.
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

	if err := verifyOrderTriggerTrust(ctx, workdir, getenv, opts); err != nil {
		return nil, err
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

		var slotPtr *time.Time
		if strings.TrimSpace(sp.Cron) != "" {
			if sched, loc, cErr := sp.ParsedCron(); cErr == nil && sched != nil {
				slot := sched.MostRecentSlot(now, loc)
				if !slot.IsZero() {
					slotPtr = &slot
				}
			}
		}

		if opts.DryRun {
			drySummary := fmt.Sprintf("would run %s (%s)", sp.Name, sp.Kind)
			if sp.Kind == OrderKindAcorn || strings.TrimSpace(sp.Acorn) != "" {
				loaded, aErr := loadOrderAcorn(sp.Acorn, workdir, opts.OrgPackDir, getenv)
				if aErr != nil {
					results = append(results, OrderRunResult{
						OrderName: sp.Name,
						Kind:      sp.Kind,
						Acorn:     sp.Acorn,
						Repo:      repo,
						Status:    "error",
						Approval:  sp.Approval,
						SlotAt:    slotPtr,
						Error:     aErr.Error(),
					})
					continue
				}
				mode := "code"
				if loaded != nil && loaded.Manifest.ArtifactMode != "" {
					mode = string(loaded.Manifest.ArtifactMode)
				}
				approvalLabel := sp.Approval
				if approvalLabel == "" {
					approvalLabel = OrderApprovalAuto
				}
				drySummary = fmt.Sprintf("would run acorn=%s (mode=%s, approval=%s, sources=%d)", sp.Acorn, mode, approvalLabel, len(sp.Sources))
			}
			results = append(results, OrderRunResult{
				OrderName: sp.Name,
				Kind:      sp.Kind,
				Acorn:     sp.Acorn,
				Repo:      repo,
				Status:    "dry_run",
				Approval:  sp.Approval,
				SlotAt:    slotPtr,
				Summary:   drySummary,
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
		status, summary, runErr := executeOrder(orderCtx, sp, workdir, getenv, opts, slotPtr)
		cancel()
		finished := nowFn()
		durMs := finished.Sub(start).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}

		res := OrderRunResult{
			OrderName:  sp.Name,
			Kind:       sp.Kind,
			Acorn:      sp.Acorn,
			Repo:       repo,
			Status:     status,
			Approval:   sp.Approval,
			SlotAt:     slotPtr,
			Summary:    truncateOrderSummary(summary),
			DurationMs: durMs,
		}
		if runErr != nil {
			res.Status = "error"
			res.Error = runErr.Error()
		} else if sp.Approval == OrderApprovalPWAFaceID {
			res.Status = "draft_pending_approval"
			appendOrderApprovalEscalation(ledgerDir, opts.Session, sp, res.Summary, start, nowFn)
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

		_ = appendOrderHistoryRecord(ledgerDir, OrderRunRecord{
			Name:       sp.Name,
			Kind:       sp.Kind,
			Acorn:      sp.Acorn,
			SlotAt:     slotPtr,
			StartedAt:  start,
			FinishedAt: finished,
			Status:     res.Status,
			Approval:   sp.Approval,
			Summary:    res.Summary,
			DryRun:     false,
			Error:      res.Error,
		})

		results = append(results, res)
	}
	return results, nil
}

func loadOrderAcorn(name, workdir, orgPackDir string, getenv func(string) string) (*acorn.Acorn, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, errors.New("acorn name is empty")
	}
	resolvedOrg := ResolveOrgPackDir(orgPackDir, workdir, getenv)
	return acorn.Load(trimmed, acorn.LoadOptions{
		OrgPackDir: resolvedOrg,
		Getenv:     getenv,
	})
}

func executeOrder(ctx context.Context, sp OrderSpec, workdir string, getenv func(string) string, opts OrdersRunOptions, slotPtr *time.Time) (status, summary string, err error) {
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
		return runStaleWorktreeReap(ctx, workdir, opts.LedgerDir, getenv, nowFn, staleAge, runCmd)
	case OrderKindCustom:
		return runCustomOrder(ctx, sp, workdir, runCmd)
	case OrderKindAcorn:
		return runAcornOrder(ctx, sp, workdir, getenv, opts, slotPtr)
	case OrderKindTriage:
		return runTriageOrder(ctx, sp, workdir, getenv, opts)
	default:
		return "error", "", fmt.Errorf("unsupported order kind %q", sp.Kind)
	}
}

func verifyOrderTriggerTrust(ctx context.Context, workdir string, getenv func(string) string, opts OrdersRunOptions) error {
	hasLabelTrigger := strings.TrimSpace(opts.TriggerLabel) != ""
	hasPRTrigger := opts.TriggerPR != nil
	if !hasLabelTrigger && !hasPRTrigger {
		return nil
	}
	trustedActors := ResolveTrustedActors(opts.TrustedActors, workdir, getenv)

	approvalsDir := strings.TrimSpace(opts.ApprovalsDir)
	if approvalsDir == "" && strings.TrimSpace(opts.LedgerDir) != "" {
		approvalsDir = filepath.Join(opts.LedgerDir, "approvals")
	} else if approvalsDir == "" {
		approvalsDir = ResolveApprovalsDir(workdir, getenv)
	}

	isApproved := func(repo string, number int, headSHA string, updatedAt time.Time) bool {
		if approvalsDir == "" {
			return false
		}
		store, err := NewApprovalIPCStore(approvalsDir, nil)
		if err != nil {
			return false
		}
		defer func() { _ = store.Close() }()
		ok, _, err := IsTriageApproved(store, TriageDedupKey(repo, number, headSHA, updatedAt))
		return err == nil && ok
	}

	if hasPRTrigger {
		decision := EvaluatePRTrustGate(*opts.TriggerPR, trustedActors)
		if !decision.Allowed {
			repo := strings.TrimSpace(opts.TriggerRepo)
			if repo == "" {
				repo = strings.TrimSpace(opts.TriggerPR.BaseRepoFullName)
			}
			labelOK := hasLabelTrigger && VerifyLabelActorGate(ctx, opts.Timeline, repo, opts.TriggerPR.Number, opts.TriggerLabel, trustedActors).Allowed
			if !labelOK && !isApproved(repo, opts.TriggerPR.Number, opts.TriggerPR.HeadSHA, opts.TriggerPR.UpdatedAt) {
				return fmt.Errorf("order dispatch blocked by PR trust gate: %s", decision.Reason)
			}
		}
	}

	if hasLabelTrigger {
		repo := strings.TrimSpace(opts.TriggerRepo)
		num := opts.TriggerNumber
		if num <= 0 && opts.TriggerPR != nil {
			num = opts.TriggerPR.Number
		}
		gate := VerifyLabelActorGate(ctx, opts.Timeline, repo, num, opts.TriggerLabel, trustedActors)
		if !gate.Allowed {
			var sha string
			var updated time.Time
			if opts.TriggerPR != nil {
				sha = opts.TriggerPR.HeadSHA
				updated = opts.TriggerPR.UpdatedAt
			}
			if !isApproved(repo, num, sha, updated) {
				return fmt.Errorf("order dispatch blocked by label actor gate: %s", gate.Reason)
			}
		}
	}
	return nil
}

func runTriageOrder(ctx context.Context, sp OrderSpec, workdir string, getenv func(string) string, opts OrdersRunOptions) (string, string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "error", "", ctx.Err()
	}
	repos := append([]string(nil), sp.Repos...)
	if len(repos) == 0 {
		if owner, repo, err := ResolveGitHubRepo(workdir); err == nil && owner != "" && repo != "" {
			repos = []string{owner + "/" + repo}
		}
	}
	if len(repos) == 0 {
		return "ok", "triage: no repositories configured", nil
	}
	cfg, ok, err := ResolveGHAppConfig(workdir, getenv)
	if err != nil || !ok {
		return "ok", fmt.Sprintf("triage: read-only scan skipped (no GitHub App configured for %d repo(s))", len(repos)), nil
	}
	ts := NewGHAppTokenSource(cfg)
	client := NewGHClient(cfg.APIBaseURL, ts.For("triage", repos...), cfg.HTTPClient)
	trusted := ResolveTrustedActors(opts.TrustedActors, workdir, getenv)
	ledgerDir := strings.TrimSpace(opts.LedgerDir)
	if ledgerDir == "" {
		ledgerDir = ResolveLedgerDir(workdir)
	}
	approvalsDir := strings.TrimSpace(opts.ApprovalsDir)
	if approvalsDir == "" {
		approvalsDir = filepath.Join(ledgerDir, "approvals")
	}

	opened := 0
	for _, fullRepo := range repos {
		owner, repoName, splitErr := splitOwnerRepo(fullRepo)
		if splitErr != nil {
			continue
		}
		prs, prErr := client.ListPullRequestsWithProvenance(ctx, owner, repoName, "open", 20)
		if prErr != nil {
			continue
		}
		for _, pr := range prs {
			decision := EvaluatePRTrustGate(pr, trusted)
			if decision.Allowed {
				continue
			}
			cand := TriageCandidate{
				Kind:              decision.Kind,
				Repo:              fullRepo,
				Number:            pr.Number,
				Title:             pr.Title,
				Body:              pr.Body,
				URL:               pr.HTMLURL,
				AuthorLogin:       pr.AuthorLogin,
				AuthorType:        pr.AuthorType,
				AuthorAssociation: pr.AuthorAssociation,
				HeadRef:           pr.HeadRef,
				BaseRef:           pr.BaseRef,
				HeadSHA:           pr.HeadSHA,
				HeadRepoFullName:  pr.HeadRepoFullName,
				BaseRepoFullName:  pr.BaseRepoFullName,
				IsFork:            pr.IsFork,
				UpdatedAt:         pr.UpdatedAt,
			}
			res, emitErr := EmitTriageApproval(ctx, nil, cand, AssessTriageCandidate(cand, ""), TriageOptions{
				Workdir:      workdir,
				LedgerDir:    ledgerDir,
				ApprovalsDir: approvalsDir,
				Session:      opts.Session,
				Now:          opts.Now,
			})
			if emitErr == nil && res.Created {
				opened++
			}
		}
	}
	return "ok", fmt.Sprintf("triage: scanned %d repo(s), opened %d approval card(s)", len(repos), opened), nil
}

func runAcornOrder(
	ctx context.Context,
	sp OrderSpec,
	workdir string,
	getenv func(string) string,
	opts OrdersRunOptions,
	slotPtr *time.Time,
) (string, string, error) {
	loaded, err := loadOrderAcorn(sp.Acorn, workdir, opts.OrgPackDir, getenv)
	if err != nil {
		return "error", "", err
	}
	if opts.RunAcorn != nil {
		return opts.RunAcorn(ctx, AcornOrderRunRequest{
			Order:   sp,
			Acorn:   loaded,
			Workdir: workdir,
			Sources: append([]string(nil), sp.Sources...),
			DryRun:  opts.DryRun,
			SlotAt:  slotPtr,
		})
	}
	mode := "code"
	if loaded != nil && loaded.Manifest.ArtifactMode != "" {
		mode = string(loaded.Manifest.ArtifactMode)
	}
	return "ok", fmt.Sprintf("resolved acorn %s (mode=%s, sources=%d)", sp.Acorn, mode, len(sp.Sources)), nil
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
	ctx context.Context,
	workdir string,
	ledgerDir string,
	getenv func(string) string,
	nowFn func() time.Time,
	staleAge time.Duration,
	runCmd func(context.Context, string, string, ...string) ([]byte, error),
) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	wtRoot := StateWorktreesDir(getenv)
	entries, err := os.ReadDir(wtRoot)
	reaped := 0
	kept := 0
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "error", "", fmt.Errorf("read worktrees dir %s: %w", wtRoot, err)
		}
	} else {
		absWorkdir, _ := filepath.Abs(workdir)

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
				_, _ = runCmd(ctx, workdir, "git", "worktree", "remove", "--force", candidate)
			}
			if rmErr := os.RemoveAll(candidate); rmErr == nil {
				reaped++
			} else {
				kept++
			}
		}
	}

	cleanupOpts := PostMergeCleanupOptions{
		Workdir:    workdir,
		LedgerDir:  ledgerDir,
		Getenv:     getenv,
		Now:        nowFn,
		SkipRemote: true,
	}
	sweepRes, sweepErr := SweepDeferredCleanups(ctx, cleanupOpts)
	threshRes, threshErr := EvaluateAndSweepThreshold(ctx, cleanupOpts)

	summary := fmt.Sprintf("reaped %d stale worktrees, kept %d; deferred_swept=%d", reaped, kept, sweepRes.Cleaned)
	if sweepErr != nil {
		summary += fmt.Sprintf(" (sweep_err=%v)", sweepErr)
	}
	if threshErr == nil {
		summary += fmt.Sprintf("; worktrees=%d branches=%d threshold_exceeded=%t", threshRes.Worktrees, threshRes.LocalBranches, threshRes.Exceeded)
	}
	return "ok", summary, nil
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

func appendOrderHistoryRecord(ledgerDir string, rec OrderRunRecord) error {
	if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(ledgerDir, ordersHistoryFileName)
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.Write(append(data, '\n'))
	return err
}

// LoadOrderHistory reads persisted order run records from orders-history.jsonl,
// optionally filtered by orderName, ordered newest-first, capped at limit when limit > 0.
func LoadOrderHistory(opts OrdersRunOptions, orderName string, limit int) ([]OrderRunRecord, error) {
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	ledgerDir := strings.TrimSpace(opts.LedgerDir)
	if ledgerDir == "" {
		ledgerDir = ResolveLedgerDir(workdir)
	}

	path := filepath.Join(ledgerDir, ordersHistoryFileName)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	filter := strings.TrimSpace(orderName)
	var records []OrderRunRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec OrderRunRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if filter != "" && rec.Name != filter {
			continue
		}
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	// Reverse to newest-first.
	for i, j := 0, len(records)-1; i < j; i, j = i+1, j-1 {
		records[i], records[j] = records[j], records[i]
	}
	if limit > 0 && len(records) > limit {
		records = records[:limit]
	}
	return records, nil
}

func appendOrderApprovalEscalation(ledgerDir, session string, sp OrderSpec, summary string, ts time.Time, nowFn func() time.Time) {
	store, _, err := ledger.Open(ledger.Options{
		Dir:                ledgerDir,
		Fsync:              ledger.FsyncAlways,
		DisableAutoCompact: true,
		Now:                nowFn,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()

	escID := fmt.Sprintf("order:%s:%d", sp.Name, ts.Unix())
	payload, err := json.Marshal(ledger.EscalationInfo{
		ID:      escID,
		Pane:    "orders",
		Reason:  fmt.Sprintf("order %s (%s) draft awaiting PWA Face ID approval", sp.Name, sp.Acorn),
		Kind:    "face_id_signoff",
		Summary: summary,
	})
	if err != nil {
		return
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    ledger.EventEscalationOpened,
		Session: session,
		Pane:    "orders",
		TaskID:  sp.Name,
		Payload: payload,
	})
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
