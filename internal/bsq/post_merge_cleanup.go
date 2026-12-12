package bsq

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// Defer reason constants recorded in PostMergeCleanupResult and CLEANUP_DEFERRED ledger events.
const (
	CleanupDeferReasonDirtyWorktree     = "dirty_worktree"
	CleanupDeferReasonActiveWorkdir     = "active_workdir"
	CleanupDeferReasonPrimaryWorktree   = "primary_worktree"
	CleanupDeferReasonActiveSignedLease = "active_signed_lease"

	WorktreeLeaseVersion    = 1
	WorktreeLeaseRelPath    = ".bsq/worktree-lease.json"
	DefaultWorktreeLeaseTTL = 2 * time.Hour

	EnvCleanupThreshold     = "BSQ_CLEANUP_THRESHOLD"
	DefaultCleanupThreshold = 20
)

type RemoteBranchDeleteResult struct {
	Owner          string `json:"owner"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Deleted        bool   `json:"deleted"`
	AlreadyDeleted bool   `json:"already_deleted"`
}

type GitWorktreeInfo struct {
	Path, Head, Branch, RawBranch             string
	Bare, Detached, Prunable, Locked, Primary bool
}

type CleanupLedgerPayload struct {
	Branch         string `json:"branch"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	PRNumber       int    `json:"pr_number,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Owner          string `json:"owner,omitempty"`
	Repo           string `json:"repo,omitempty"`
	RemoteDeleted  bool   `json:"remote_deleted,omitempty"`
	AlreadyDeleted bool   `json:"already_deleted,omitempty"`
}

type PostMergeCleanupOptions struct {
	Workdir, CallerWorkdir, Branch, DefaultBranch, Owner, Repo, Session, Pane, TaskID, LedgerDir, GrantKeyPath string
	PRNumber                                                                                                   int
	GHClient                                                                                                   *GHClient
	DeleteRemoteBranchFn                                                                                       func(ctx context.Context, owner, repo, branch string) (RemoteBranchDeleteResult, error)
	ReapWorktreeLeaseFn                                                                                        func(worktreePath string) error
	Getenv                                                                                                     func(string) string
	Now                                                                                                        func() time.Time
	SkipRemote, SkipDuplicateDeferEvent                                                                        bool
}

type PostMergeCleanupResult struct {
	Branch               string `json:"branch"`
	WorktreePath         string `json:"worktree_path,omitempty"`
	RemoteDeleted        bool   `json:"remote_deleted,omitempty"`
	RemoteAlreadyDeleted bool   `json:"remote_already_deleted,omitempty"`
	WorktreeRemoved      bool   `json:"worktree_removed,omitempty"`
	LocalBranchDeleted   bool   `json:"local_branch_deleted,omitempty"`
	Deferred             bool   `json:"deferred,omitempty"`
	DeferReason          string `json:"defer_reason,omitempty"`
}

type SweepDeferredResult struct {
	Checked  int                      `json:"checked"`
	Cleaned  int                      `json:"cleaned"`
	Deferred int                      `json:"deferred"`
	Results  []PostMergeCleanupResult `json:"results,omitempty"`
}

func normalizeBranchName(branch string) string {
	trimmed := strings.TrimSpace(branch)
	if len(trimmed) >= len("refs/heads/") && strings.EqualFold(trimmed[:len("refs/heads/")], "refs/heads/") {
		trimmed = trimmed[len("refs/heads/"):]
	}
	return strings.TrimSpace(trimmed)
}

// IsProtectedBranch reports whether branch is empty, HEAD, main, master, or defaultBranch.
func IsProtectedBranch(branch, defaultBranch string) bool {
	norm := strings.ToLower(normalizeBranchName(branch))
	switch norm {
	case "", "main", "master", "head":
		return true
	}
	normDefault := strings.ToLower(normalizeBranchName(defaultBranch))
	return normDefault != "" && norm == normDefault
}

func escapeBranchRefPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func (c *GHClient) DeleteRemoteBranch(ctx context.Context, owner, repo, branch string) (RemoteBranchDeleteResult, error) {
	return DeleteRemoteBranch(ctx, c, owner, repo, branch, "")
}

// DeleteRemoteBranch deletes refs/heads/<branch> via client, enforcing IsProtectedBranch.
func DeleteRemoteBranch(ctx context.Context, client *GHClient, owner, repo, branch, defaultBranch string) (RemoteBranchDeleteResult, error) {
	normBranch := normalizeBranchName(branch)
	if IsProtectedBranch(normBranch, defaultBranch) {
		return RemoteBranchDeleteResult{}, fmt.Errorf("refusing to delete protected branch %q", branch)
	}
	if err := validateOwnerRepo(owner, repo); err != nil {
		return RemoteBranchDeleteResult{}, err
	}
	if client == nil {
		return RemoteBranchDeleteResult{}, errors.New("GHClient is nil")
	}
	if client.tokens == nil {
		return RemoteBranchDeleteResult{}, errors.New("GHClient has no TokenProvider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tok, err := client.tokens.Token(ctx)
	if err != nil {
		return RemoteBranchDeleteResult{}, fmt.Errorf("acquire GitHub token: %w", err)
	}
	path := fmt.Sprintf("/repos/%s/%s/git/refs/heads/%s",
		url.PathEscape(strings.TrimSpace(owner)), url.PathEscape(strings.TrimSpace(repo)), escapeBranchRefPath(normBranch))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, client.baseURL+path, nil)
	if err != nil {
		return RemoteBranchDeleteResult{}, fmt.Errorf("build GitHub HTTP request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", ghClientAcceptHeader)
	req.Header.Set("X-GitHub-Api-Version", ghClientAPIVersion)
	req.Header.Set("User-Agent", ghClientUserAgent)

	resp, err := client.httpClient.Do(req)
	if err != nil {
		return RemoteBranchDeleteResult{}, fmt.Errorf("GitHub API DELETE %s: %w", path, err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, ghClientMaxRespBytes))
	if err != nil {
		return RemoteBranchDeleteResult{}, fmt.Errorf("read GitHub API response (DELETE %s): %w", path, err)
	}
	res := RemoteBranchDeleteResult{Owner: strings.TrimSpace(owner), Repo: strings.TrimSpace(repo), Branch: normBranch}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.Deleted = true
		return res, nil
	}
	msg := extractGHAPIErrorMessage(respBytes)
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(msg), "reference does not exist")) {
		res.AlreadyDeleted = true
		return res, nil
	}
	if msg == "" {
		return RemoteBranchDeleteResult{}, fmt.Errorf("GitHub API DELETE %s failed with HTTP %d", path, resp.StatusCode)
	}
	return RemoteBranchDeleteResult{}, fmt.Errorf("GitHub API DELETE %s failed with HTTP %d: %s", path, resp.StatusCode, msg)
}

// ParseGitWorktreePorcelain parses `git worktree list --porcelain` output.
func ParseGitWorktreePorcelain(output string) []GitWorktreeInfo {
	var worktrees []GitWorktreeInfo
	var cur *GitWorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			cur.Primary = len(worktrees) == 0
			worktrees = append(worktrees, *cur)
		}
		cur = nil
	}
	for _, rawLine := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		if cur == nil {
			cur = &GitWorktreeInfo{}
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			cur.RawBranch = strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = normalizeBranchName(cur.RawBranch)
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.Locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return worktrees
}

func resolveOwnerRepo(owner, repo, workdir string) (string, string) {
	owner, repo = strings.TrimSpace(owner), strings.TrimSpace(repo)
	if (owner == "" || repo == "") && strings.TrimSpace(workdir) != "" {
		if ro, rr, err := ResolveGitHubRepo(workdir); err == nil {
			owner = firstNonEmpty(owner, ro)
			repo = firstNonEmpty(repo, rr)
		}
	}
	return owner, repo
}

// CleanupMergedBranch performs mechanical post-merge cleanup for a confirmed merged branch.
func CleanupMergedBranch(ctx context.Context, opts PostMergeCleanupOptions) (PostMergeCleanupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	branch := normalizeBranchName(opts.Branch)
	if IsProtectedBranch(branch, opts.DefaultBranch) {
		return PostMergeCleanupResult{}, fmt.Errorf("refusing post-merge cleanup for protected branch %q", opts.Branch)
	}
	res := PostMergeCleanupResult{Branch: branch}
	owner, repo := resolveOwnerRepo(opts.Owner, opts.Repo, opts.Workdir)

	if !opts.SkipRemote {
		var remoteRes RemoteBranchDeleteResult
		var err error
		if opts.DeleteRemoteBranchFn != nil {
			remoteRes, err = opts.DeleteRemoteBranchFn(ctx, owner, repo, branch)
		} else if opts.GHClient != nil && owner != "" && repo != "" {
			remoteRes, err = DeleteRemoteBranch(ctx, opts.GHClient, owner, repo, branch, opts.DefaultBranch)
		}
		if err != nil {
			return res, err
		}
		res.RemoteDeleted, res.RemoteAlreadyDeleted = remoteRes.Deleted, remoteRes.AlreadyDeleted
	}

	emitBranchDeleted := func() {
		appendCleanupLedgerEventBestEffort(opts, ledger.EventBranchDeleted, CleanupLedgerPayload{
			Branch: branch, WorktreePath: res.WorktreePath, PRNumber: opts.PRNumber,
			Owner: owner, Repo: repo, RemoteDeleted: res.RemoteDeleted, AlreadyDeleted: res.RemoteAlreadyDeleted,
		})
	}
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if res.RemoteDeleted {
			emitBranchDeleted()
		}
		return res, nil
	}

	worktrees, err := listGitWorktrees(ctx, workdir)
	if err != nil {
		return res, err
	}
	callerWorkdir := strings.TrimSpace(opts.CallerWorkdir)
	if callerWorkdir == "" {
		callerWorkdir, _ = os.Getwd()
	}
	canonCaller := canonicalPath(callerWorkdir)
	reapFn := opts.ReapWorktreeLeaseFn
	if reapFn == nil {
		reapFn = func(wtPath string) error { return defaultReapWorktreeLease(wtPath, opts.Getenv) }
	}

	deferCleanup := func(wtPath, reason string) (PostMergeCleanupResult, error) {
		res.Deferred, res.DeferReason = true, reason
		if !opts.SkipDuplicateDeferEvent {
			appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupDeferred, CleanupLedgerPayload{
				Branch: branch, WorktreePath: wtPath, PRNumber: opts.PRNumber, Reason: reason, Owner: owner, Repo: repo,
			})
		}
		return res, nil
	}

	for _, wt := range worktrees {
		if wt.Branch != branch {
			continue
		}
		res.WorktreePath = wt.Path
		if wt.Primary {
			return deferCleanup(wt.Path, CleanupDeferReasonPrimaryWorktree)
		}
		if canonWT := canonicalPath(wt.Path); canonCaller != "" && canonWT != "" && (canonCaller == canonWT || isSubpath(canonCaller, canonWT)) {
			return deferCleanup(wt.Path, CleanupDeferReasonActiveWorkdir)
		}
		if hasActiveSignedWorktreeLease(wt.Path, opts) {
			return deferCleanup(wt.Path, CleanupDeferReasonActiveSignedLease)
		}
		if dirty, err := isGitWorktreeDirty(ctx, wt.Path); err != nil || dirty {
			return deferCleanup(wt.Path, CleanupDeferReasonDirtyWorktree)
		}
		if err := reapFn(wt.Path); err != nil {
			return res, fmt.Errorf("reap port lease for %q: %w", wt.Path, err)
		}
		if _, err := runGitOutput(ctx, workdir, "worktree", "remove", wt.Path); err != nil {
			return res, fmt.Errorf("git worktree remove %q: %w", wt.Path, err)
		}
		res.WorktreeRemoved = true
		if _, err := runGitOutput(ctx, workdir, "worktree", "prune"); err != nil {
			return res, fmt.Errorf("git worktree prune: %w", err)
		}
		appendCleanupLedgerEventBestEffort(opts, ledger.EventWorktreeCleaned, CleanupLedgerPayload{
			Branch: branch, WorktreePath: wt.Path, PRNumber: opts.PRNumber,
			Owner: owner, Repo: repo, RemoteDeleted: res.RemoteDeleted, AlreadyDeleted: res.RemoteAlreadyDeleted,
		})
	}

	exists, err := gitLocalBranchExists(ctx, workdir, branch)
	if err != nil {
		return res, err
	}
	if exists {
		if err := deleteMergedLocalBranch(ctx, workdir, branch, opts.DefaultBranch); err != nil {
			return res, err
		}
		res.LocalBranchDeleted = true
		emitBranchDeleted()
	} else if res.RemoteDeleted && res.WorktreePath == "" {
		emitBranchDeleted()
	}
	return res, nil
}

// SweepDeferredCleanups reads unresolved CLEANUP_DEFERRED events and re-runs safe local cleanup.
func SweepDeferredCleanups(ctx context.Context, opts PostMergeCleanupOptions) (SweepDeferredResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ledgerDir := resolveCleanupLedgerDir(opts)
	if ledgerDir == "" {
		return SweepDeferredResult{}, nil
	}
	if _, err := os.Stat(filepath.Join(ledgerDir, "ledger.jsonl")); errors.Is(err, os.ErrNotExist) {
		return SweepDeferredResult{}, nil
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        ledger.ParseFsyncPolicy(ResolveStringConfig("", opts.Workdir, EnvLedgerFsync, DefaultLedgerFsync, opts.Getenv)),
		CompactEvery: int(ResolveInt64Config(0, opts.Workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, opts.Getenv)),
		Now:          opts.Now,
	})
	if err != nil {
		return SweepDeferredResult{}, fmt.Errorf("open ledger %q: %w", ledgerDir, err)
	}
	events, _, readErr := store.ReadAll()
	_ = store.Close()
	if readErr != nil {
		return SweepDeferredResult{}, fmt.Errorf("read ledger %q: %w", ledgerDir, readErr)
	}

	pending := make(map[string]CleanupLedgerPayload)
	var order []string
	makeKey := func(branch, wtPath string) string {
		return normalizeBranchName(branch) + "\x00" + filepath.Clean(strings.TrimSpace(wtPath))
	}
	for _, ev := range events {
		var p CleanupLedgerPayload
		if len(ev.Payload) > 0 {
			_ = json.Unmarshal(ev.Payload, &p)
		}
		normBranch := normalizeBranchName(p.Branch)
		if normBranch == "" {
			continue
		}
		p.Branch = normBranch
		switch ev.Type {
		case ledger.EventCleanupDeferred:
			k := makeKey(normBranch, p.WorktreePath)
			if _, exists := pending[k]; !exists {
				order = append(order, k)
			}
			pending[k] = p
		case ledger.EventWorktreeCleaned:
			delete(pending, makeKey(normBranch, p.WorktreePath))
		case ledger.EventBranchDeleted:
			for k, item := range pending {
				if item.Branch == normBranch && (p.WorktreePath == "" || filepath.Clean(item.WorktreePath) == filepath.Clean(p.WorktreePath)) {
					delete(pending, k)
				}
			}
		}
	}

	var sweepRes SweepDeferredResult
	for _, k := range order {
		p, ok := pending[k]
		if !ok || IsProtectedBranch(p.Branch, opts.DefaultBranch) {
			continue
		}
		sweepRes.Checked++
		itemOpts := opts
		itemOpts.Branch = p.Branch
		itemOpts.Owner = firstNonEmpty(itemOpts.Owner, p.Owner)
		itemOpts.Repo = firstNonEmpty(itemOpts.Repo, p.Repo)
		if itemOpts.PRNumber == 0 {
			itemOpts.PRNumber = p.PRNumber
		}
		itemOpts.SkipRemote, itemOpts.SkipDuplicateDeferEvent = true, true
		res, err := CleanupMergedBranch(ctx, itemOpts)
		if err != nil {
			return sweepRes, err
		}
		sweepRes.Results = append(sweepRes.Results, res)
		if res.Deferred {
			sweepRes.Deferred++
		} else if res.WorktreeRemoved || res.LocalBranchDeleted {
			sweepRes.Cleaned++
		}
	}
	return sweepRes, nil
}

func listGitWorktrees(ctx context.Context, workdir string) ([]GitWorktreeInfo, error) {
	out, err := runGitOutput(ctx, workdir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list --porcelain: %w", err)
	}
	return ParseGitWorktreePorcelain(out), nil
}

func isGitWorktreeDirty(ctx context.Context, worktreePath string) (bool, error) {
	out, err := runGitOutput(ctx, worktreePath, "status", "--porcelain")
	if err != nil {
		return true, fmt.Errorf("git status --porcelain in %q: %w", worktreePath, err)
	}
	return strings.TrimSpace(out) != "", nil
}

func gitLocalBranchExists(ctx context.Context, workdir, branch string) (bool, error) {
	ref := "refs/heads/" + normalizeBranchName(branch)
	err := exec.CommandContext(ctx, "git", "-C", workdir, "show-ref", "--verify", "--quiet", ref).Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git show-ref %q: %w", ref, err)
}

func deleteMergedLocalBranch(ctx context.Context, workdir, branch, defaultBranch string) error {
	norm := normalizeBranchName(branch)
	if IsProtectedBranch(norm, defaultBranch) {
		return fmt.Errorf("refusing to delete protected local branch %q", branch)
	}
	if _, err := runGitOutput(ctx, workdir, "branch", "-D", norm); err != nil {
		return fmt.Errorf("git branch -D %s: %w", norm, err)
	}
	return nil
}

func defaultReapWorktreeLease(worktreePath string, getenv func(string) string) error {
	canonTarget := canonicalPath(worktreePath)
	if canonTarget == "" {
		return nil
	}
	leases, err := ListPortLeases(PortLeaseOptions{Getenv: getenv})
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.WorktreePath != "" && canonicalPath(l.WorktreePath) == canonTarget {
			if _, reapErr := ReapAndReleaseLease(PortLeaseOptions{Getenv: getenv, WorktreePath: l.WorktreePath}, l, nil); reapErr != nil {
				return reapErr
			}
		}
	}
	return nil
}

func canonicalPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func isSubpath(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveCleanupLedgerDir(opts PostMergeCleanupOptions) string {
	if d := strings.TrimSpace(opts.LedgerDir); d != "" {
		return d
	}
	if w := strings.TrimSpace(opts.Workdir); w != "" {
		return ResolveLedgerDir(w)
	}
	return ""
}

func appendCleanupLedgerEventBestEffort(opts PostMergeCleanupOptions, evType ledger.EventType, payload any) {
	ledgerDir := resolveCleanupLedgerDir(opts)
	if ledgerDir == "" {
		return
	}
	appendGateLedgerEventBestEffort(opts.Workdir, ledgerDir, 0o750, false, opts.Getenv, opts.Now, evType, opts.Session, opts.Pane, opts.TaskID, payload)
}

// WorktreeLease binds a worktree path, holder, session, and branch to an HMAC-SHA256 signature.
type WorktreeLease struct {
	Version      int    `json:"version"`
	WorktreePath string `json:"worktree_path"`
	Holder       string `json:"holder"`
	Session      string `json:"session"`
	Branch       string `json:"branch"`
	IssuedAt     string `json:"issued_at"`
	ExpiresAt    string `json:"expires_at"`
	Signature    string `json:"signature"`
}

type WorktreeLeaseOptions struct {
	Workdir, GrantKeyPath string
	Getenv                func(string) string
	Now                   func() time.Time
}

type WorktreeLeaseRequest struct {
	WorktreePath, Holder, Session, Branch string
	TTL                                   time.Duration
}

func (o WorktreeLeaseOptions) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func computeWorktreeLeaseMAC(key []byte, lease WorktreeLease) (string, error) {
	lease.Signature = ""
	payload, err := json.Marshal(lease)
	if err != nil {
		return "", fmt.Errorf("marshal worktree lease payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// IssueWorktreeLease creates and persists an HMAC-SHA256 signed WorktreeLease.
func IssueWorktreeLease(opts WorktreeLeaseOptions, req WorktreeLeaseRequest) (WorktreeLease, error) {
	canonWT := canonicalPath(req.WorktreePath)
	if canonWT == "" {
		return WorktreeLease{}, errors.New("worktree path is required")
	}
	holder := strings.TrimSpace(req.Holder)
	if holder == "" {
		return WorktreeLease{}, errors.New("lease holder is required")
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = DefaultWorktreeLeaseTTL
	}
	keyPath := ResolveGrantKeyPath(opts.GrantKeyPath, opts.Workdir, opts.Getenv)
	key, err := LoadOrCreateGrantKey(keyPath)
	if err != nil {
		return WorktreeLease{}, fmt.Errorf("load grant key for worktree lease: %w", err)
	}
	now := opts.now()
	lease := WorktreeLease{
		Version: WorktreeLeaseVersion, WorktreePath: canonWT, Holder: holder,
		Session: strings.TrimSpace(req.Session), Branch: normalizeBranchName(req.Branch),
		IssuedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(ttl).Format(time.RFC3339),
	}
	sig, err := computeWorktreeLeaseMAC(key, lease)
	if err != nil {
		return WorktreeLease{}, err
	}
	lease.Signature = sig

	leasePath := filepath.Join(canonWT, WorktreeLeaseRelPath)
	if err := os.MkdirAll(filepath.Dir(leasePath), 0o700); err != nil {
		return WorktreeLease{}, fmt.Errorf("create worktree lease dir %q: %w", filepath.Dir(leasePath), err)
	}
	if err := WriteJSONAtomic(leasePath, lease, 0o600); err != nil {
		return WorktreeLease{}, fmt.Errorf("install worktree lease %q: %w", leasePath, err)
	}
	if err := EnsureGitInfoExcludeOptional(canonWT, WorktreeLeaseRelPath); err != nil {
		return WorktreeLease{}, fmt.Errorf("exclude worktree lease in git: %w", err)
	}
	return lease, nil
}

// VerifyWorktreeLease validates the lease schema, expiry against now, and HMAC-SHA256 signature.
func VerifyWorktreeLease(opts WorktreeLeaseOptions, lease WorktreeLease, now time.Time) error {
	if lease.Version != WorktreeLeaseVersion {
		return fmt.Errorf("unsupported worktree lease version %d", lease.Version)
	}
	if strings.TrimSpace(lease.WorktreePath) == "" {
		return errors.New("worktree lease missing worktree_path")
	}
	if strings.TrimSpace(lease.Holder) == "" {
		return errors.New("worktree lease missing holder")
	}
	if _, err := time.Parse(time.RFC3339, lease.IssuedAt); err != nil {
		return fmt.Errorf("invalid worktree lease issued_at: %w", err)
	}
	expiresAt, err := time.Parse(time.RFC3339, lease.ExpiresAt)
	if err != nil {
		return fmt.Errorf("invalid worktree lease expires_at: %w", err)
	}
	if now.IsZero() {
		now = opts.now()
	}
	if now.UTC().After(expiresAt.UTC()) {
		return fmt.Errorf("worktree lease expired at %s", lease.ExpiresAt)
	}
	if len(lease.Signature) != 64 {
		return errors.New("worktree lease signature has invalid length")
	}
	gotSig, err := hex.DecodeString(lease.Signature)
	if err != nil {
		return fmt.Errorf("decode worktree lease signature: %w", err)
	}
	keyPath := ResolveGrantKeyPath(opts.GrantKeyPath, opts.Workdir, opts.Getenv)
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("read grant key %q: %w", keyPath, err)
	}
	expectedHex, err := computeWorktreeLeaseMAC(key, lease)
	if err != nil {
		return err
	}
	expectedSig, err := hex.DecodeString(expectedHex)
	if err != nil {
		return err
	}
	if !hmac.Equal(gotSig, expectedSig) {
		return errors.New("worktree lease signature mismatch")
	}
	return nil
}

// ReleaseWorktreeLease removes any persisted signed lease files for worktreePath.
func ReleaseWorktreeLease(_ WorktreeLeaseOptions, worktreePath string) error {
	canonWT := canonicalPath(worktreePath)
	if canonWT == "" {
		return errors.New("worktree path is required")
	}
	p := filepath.Join(canonWT, WorktreeLeaseRelPath)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove worktree lease %q: %w", p, err)
	}
	return nil
}

func readSignedWorktreeLease(worktreePath string) (WorktreeLease, bool, error) {
	canonWT := canonicalPath(worktreePath)
	if canonWT == "" {
		return WorktreeLease{}, false, nil
	}
	data, err := os.ReadFile(filepath.Join(canonWT, WorktreeLeaseRelPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WorktreeLease{}, false, nil
		}
		return WorktreeLease{}, false, err
	}
	var lease WorktreeLease
	if err := json.Unmarshal(data, &lease); err != nil {
		return WorktreeLease{}, false, err
	}
	return lease, true, nil
}

func verifyWorktreeLeaseAt(opts WorktreeLeaseOptions, wtPath string, now time.Time) (WorktreeLease, bool) {
	lease, ok, err := readSignedWorktreeLease(wtPath)
	if err != nil || !ok || canonicalPath(lease.WorktreePath) != canonicalPath(wtPath) {
		return WorktreeLease{}, false
	}
	return lease, VerifyWorktreeLease(opts, lease, now) == nil
}

// ListActiveWorktreeLeases inspects all git worktrees in opts.Workdir and returns valid active leases.
func ListActiveWorktreeLeases(opts WorktreeLeaseOptions, now time.Time) ([]WorktreeLease, error) {
	if strings.TrimSpace(opts.Workdir) == "" {
		return nil, nil
	}
	worktrees, err := listGitWorktrees(context.Background(), opts.Workdir)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = opts.now()
	}
	var active []WorktreeLease
	for _, wt := range worktrees {
		if lease, ok := verifyWorktreeLeaseAt(opts, wt.Path, now); ok {
			active = append(active, lease)
		}
	}
	return active, nil
}

func hasActiveSignedWorktreeLease(worktreePath string, opts PostMergeCleanupOptions) bool {
	leaseOpts := WorktreeLeaseOptions{Workdir: opts.Workdir, GrantKeyPath: opts.GrantKeyPath, Getenv: opts.Getenv, Now: opts.Now}
	_, ok := verifyWorktreeLeaseAt(leaseOpts, worktreePath, leaseOpts.now())
	return ok
}

// ResolveCleanupThreshold resolves the worktree/branch count threshold.
func ResolveCleanupThreshold(workdir string, getenv func(string) string) int {
	if val := int(ResolveInt64Config(0, workdir, EnvCleanupThreshold, DefaultCleanupThreshold, getenv)); val > 0 {
		return val
	}
	return DefaultCleanupThreshold
}

// CountWorktreesAndBranches returns the current number of git worktrees and local branches in repoDir.
func CountWorktreesAndBranches(repoDir string) (int, int, error) {
	dir := strings.TrimSpace(repoDir)
	if dir == "" {
		return 0, 0, errors.New("repoDir is required")
	}
	wts, err := listGitWorktrees(context.Background(), dir)
	if err != nil {
		return 0, 0, err
	}
	out, err := runGitOutput(context.Background(), dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return 0, 0, fmt.Errorf("git for-each-ref refs/heads: %w", err)
	}
	branchCount := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			branchCount++
		}
	}
	return len(wts), branchCount, nil
}

type CleanupThresholdPayload struct {
	Worktrees     int    `json:"worktrees"`
	LocalBranches int    `json:"local_branches"`
	Threshold     int    `json:"threshold"`
	Owner         string `json:"owner,omitempty"`
	Repo          string `json:"repo,omitempty"`
}

type ThresholdSweepResult struct {
	Worktrees     int                      `json:"worktrees"`
	LocalBranches int                      `json:"local_branches"`
	Threshold     int                      `json:"threshold"`
	Exceeded      bool                     `json:"exceeded"`
	Sweep         SweepDeferredResult      `json:"sweep"`
	MergedCleaned []PostMergeCleanupResult `json:"merged_cleaned,omitempty"`
}

// EvaluateAndSweepThreshold checks worktree and local branch counts against ResolveCleanupThreshold.
func EvaluateAndSweepThreshold(ctx context.Context, opts PostMergeCleanupOptions) (ThresholdSweepResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wtCount, branchCount, err := CountWorktreesAndBranches(opts.Workdir)
	if err != nil {
		return ThresholdSweepResult{}, err
	}
	threshold := ResolveCleanupThreshold(opts.Workdir, opts.Getenv)
	res := ThresholdSweepResult{
		Worktrees: wtCount, LocalBranches: branchCount, Threshold: threshold,
		Exceeded: wtCount >= threshold || branchCount >= threshold,
	}
	if !res.Exceeded {
		return res, nil
	}
	owner, repo := resolveOwnerRepo(opts.Owner, opts.Repo, opts.Workdir)
	appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupThresholdExceeded, CleanupThresholdPayload{
		Worktrees: wtCount, LocalBranches: branchCount, Threshold: threshold, Owner: owner, Repo: repo,
	})
	sweepRes, err := SweepDeferredCleanups(ctx, opts)
	if err != nil {
		return res, err
	}
	res.Sweep = sweepRes

	seenBranches := make(map[string]bool)
	for _, r := range sweepRes.Results {
		if r.Branch != "" {
			seenBranches[r.Branch] = true
		}
	}
	if mergedBranches, err := listMergedLocalBranches(ctx, opts.Workdir, opts.DefaultBranch); err == nil {
		for _, b := range mergedBranches {
			if seenBranches[b] || IsProtectedBranch(b, opts.DefaultBranch) {
				continue
			}
			seenBranches[b] = true
			itemOpts := opts
			itemOpts.Branch, itemOpts.SkipRemote, itemOpts.SkipDuplicateDeferEvent = b, true, true
			cRes, cErr := CleanupMergedBranch(ctx, itemOpts)
			if cErr != nil {
				return res, cErr
			}
			res.MergedCleaned = append(res.MergedCleaned, cRes)
		}
	}
	return res, nil
}

func listMergedLocalBranches(ctx context.Context, workdir, defaultBranch string) ([]string, error) {
	base := normalizeBranchName(defaultBranch)
	if base == "" {
		for _, candidate := range []string{"main", "master"} {
			if ok, err := gitLocalBranchExists(ctx, workdir, candidate); err == nil && ok {
				base = candidate
				break
			}
		}
	}
	if base == "" {
		base = "HEAD"
	}
	out, err := runGitOutput(ctx, workdir, "branch", "--merged", base, "--format=%(refname:short)")
	if err != nil {
		return nil, fmt.Errorf("git branch --merged %s: %w", base, err)
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		if b := normalizeBranchName(line); b != "" {
			branches = append(branches, b)
		}
	}
	return branches, nil
}
