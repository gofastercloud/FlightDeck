package bsq

import (
	"bytes"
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

	// WorktreeLeaseVersion is the current schema version for signed worktree leases.
	WorktreeLeaseVersion = 1
	// WorktreeLeaseRelPath is the worktree-relative path to the signed worktree lease.
	WorktreeLeaseRelPath       = ".bsq/worktree-lease.json"
	LegacyWorktreeLeaseRelPath = ".flightdeck/worktree-lease.json"
	DefaultWorktreeLeaseTTL    = 2 * time.Hour

	// EnvCleanupThreshold configures the worktree/branch count threshold that
	// triggers an automatic cleanup sweep.
	EnvCleanupThreshold     = "BSQ_CLEANUP_THRESHOLD"
	DefaultCleanupThreshold = 20
)

// RemoteBranchDeleteResult describes the outcome of deleting a remote GitHub branch.
type RemoteBranchDeleteResult struct {
	Owner          string `json:"owner"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Deleted        bool   `json:"deleted"`
	AlreadyDeleted bool   `json:"already_deleted"`
}

// GitWorktreeInfo describes a single worktree entry parsed from `git worktree list --porcelain`.
type GitWorktreeInfo struct {
	Path      string
	Head      string
	Branch    string
	RawBranch string
	Bare      bool
	Detached  bool
	Prunable  bool
	Locked    bool
	Primary   bool
}

// CleanupLedgerPayload is the structured JSON payload emitted for BRANCH_DELETED,
// WORKTREE_CLEANED, and CLEANUP_DEFERRED ledger events.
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

// PostMergeCleanupOptions configures mechanical post-merge remote branch,
// local worktree, port-lease, and local branch cleanup.
type PostMergeCleanupOptions struct {
	Workdir       string
	CallerWorkdir string
	Branch        string
	DefaultBranch string
	Owner         string
	Repo          string
	PRNumber      int
	Session       string
	Pane          string
	TaskID        string
	LedgerDir     string
	GrantKeyPath  string

	GHClient             *GHClient
	DeleteRemoteBranchFn func(ctx context.Context, owner, repo, branch string) (RemoteBranchDeleteResult, error)
	ReapWorktreeLeaseFn  func(worktreePath string) error
	Getenv               func(string) string
	Now                  func() time.Time

	// SkipRemote skips remote branch deletion (used during local-only sweeps).
	SkipRemote bool
	// SkipDuplicateDeferEvent suppresses writing a duplicate CLEANUP_DEFERRED
	// event when a worktree remains deferred during a sweep.
	SkipDuplicateDeferEvent bool
}

// PostMergeCleanupResult summarises the actions taken by CleanupMergedBranch.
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

// SweepDeferredResult summarises an opportunistic sweep of previously deferred cleanups.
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

// IsProtectedBranch reports whether branch is empty, HEAD, main, master,
// or matches defaultBranch (case-insensitive, trimmed, and stripping refs/heads/).
func IsProtectedBranch(branch, defaultBranch string) bool {
	norm := strings.ToLower(normalizeBranchName(branch))
	switch norm {
	case "", "main", "master", "head":
		return true
	}
	normDefault := strings.ToLower(normalizeBranchName(defaultBranch))
	if normDefault != "" && norm == normDefault {
		return true
	}
	return false
}

func escapeBranchRefPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// DeleteRemoteBranch deletes refs/heads/<branch> via the GitHub REST API.
// Protected branches are unconditionally rejected before any HTTP call.
// HTTP 404 Not Found and 422 "Reference does not exist" are treated idempotently
// as AlreadyDeleted: true with a nil error.
func (c *GHClient) DeleteRemoteBranch(ctx context.Context, owner, repo, branch string) (RemoteBranchDeleteResult, error) {
	return DeleteRemoteBranch(ctx, c, owner, repo, branch, "")
}

// DeleteRemoteBranch deletes refs/heads/<branch> via client, enforcing IsProtectedBranch
// against defaultBranch before issuing the HTTP DELETE request.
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

	path := fmt.Sprintf(
		"/repos/%s/%s/git/refs/heads/%s",
		url.PathEscape(strings.TrimSpace(owner)),
		url.PathEscape(strings.TrimSpace(repo)),
		escapeBranchRefPath(normBranch),
	)
	endpoint := client.baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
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

	res := RemoteBranchDeleteResult{
		Owner:  strings.TrimSpace(owner),
		Repo:   strings.TrimSpace(repo),
		Branch: normBranch,
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.Deleted = true
		return res, nil
	}

	msg := extractGHAPIErrorMessage(respBytes)
	if resp.StatusCode == http.StatusNotFound {
		res.AlreadyDeleted = true
		return res, nil
	}
	if resp.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(msg), "reference does not exist") {
		res.AlreadyDeleted = true
		return res, nil
	}

	if msg == "" {
		return RemoteBranchDeleteResult{}, fmt.Errorf("GitHub API DELETE %s failed with HTTP %d", path, resp.StatusCode)
	}
	return RemoteBranchDeleteResult{}, fmt.Errorf("GitHub API DELETE %s failed with HTTP %d: %s", path, resp.StatusCode, msg)
}

// ParseGitWorktreePorcelain parses `git worktree list --porcelain` output into
// structured GitWorktreeInfo entries, marking the first entry as Primary.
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

	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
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
			rawBranch := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.RawBranch = rawBranch
			cur.Branch = normalizeBranchName(rawBranch)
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

// CleanupMergedBranch performs mechanical post-merge cleanup for a confirmed
// merged branch: protected-branch guard, remote branch deletion, safe local
// worktree inspection/reaping/removal, local branch deletion, and structured
// ledger event emission.
func CleanupMergedBranch(ctx context.Context, opts PostMergeCleanupOptions) (PostMergeCleanupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	branch := normalizeBranchName(opts.Branch)
	if IsProtectedBranch(branch, opts.DefaultBranch) {
		return PostMergeCleanupResult{}, fmt.Errorf("refusing post-merge cleanup for protected branch %q", opts.Branch)
	}

	res := PostMergeCleanupResult{
		Branch: branch,
	}

	owner := strings.TrimSpace(opts.Owner)
	repo := strings.TrimSpace(opts.Repo)
	if (owner == "" || repo == "") && strings.TrimSpace(opts.Workdir) != "" {
		if resolvedOwner, resolvedRepo, err := ResolveGitHubRepo(opts.Workdir); err == nil {
			if owner == "" {
				owner = resolvedOwner
			}
			if repo == "" {
				repo = resolvedRepo
			}
		}
	}

	if !opts.SkipRemote {
		switch {
		case opts.DeleteRemoteBranchFn != nil:
			remoteRes, err := opts.DeleteRemoteBranchFn(ctx, owner, repo, branch)
			if err != nil {
				return res, err
			}
			res.RemoteDeleted = remoteRes.Deleted
			res.RemoteAlreadyDeleted = remoteRes.AlreadyDeleted
		case opts.GHClient != nil && owner != "" && repo != "":
			remoteRes, err := DeleteRemoteBranch(ctx, opts.GHClient, owner, repo, branch, opts.DefaultBranch)
			if err != nil {
				return res, err
			}
			res.RemoteDeleted = remoteRes.Deleted
			res.RemoteAlreadyDeleted = remoteRes.AlreadyDeleted
		}
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if res.RemoteDeleted {
			appendCleanupLedgerEventBestEffort(opts, ledger.EventBranchDeleted, CleanupLedgerPayload{
				Branch:         branch,
				PRNumber:       opts.PRNumber,
				Owner:          owner,
				Repo:           repo,
				RemoteDeleted:  res.RemoteDeleted,
				AlreadyDeleted: res.RemoteAlreadyDeleted,
			})
		}
		return res, nil
	}

	worktrees, err := listGitWorktrees(ctx, workdir)
	if err != nil {
		return res, err
	}

	callerWorkdir := strings.TrimSpace(opts.CallerWorkdir)
	if callerWorkdir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			callerWorkdir = wd
		}
	}
	canonCaller := canonicalPath(callerWorkdir)

	var matching []GitWorktreeInfo
	for _, wt := range worktrees {
		if wt.Branch == branch {
			matching = append(matching, wt)
		}
	}

	if len(matching) == 0 {
		exists, err := gitLocalBranchExists(ctx, workdir, branch)
		if err != nil {
			return res, err
		}
		if exists {
			if err := deleteMergedLocalBranch(ctx, workdir, branch, opts.DefaultBranch); err != nil {
				return res, err
			}
			res.LocalBranchDeleted = true
		}
		if res.LocalBranchDeleted || res.RemoteDeleted {
			appendCleanupLedgerEventBestEffort(opts, ledger.EventBranchDeleted, CleanupLedgerPayload{
				Branch:         branch,
				PRNumber:       opts.PRNumber,
				Owner:          owner,
				Repo:           repo,
				RemoteDeleted:  res.RemoteDeleted,
				AlreadyDeleted: res.RemoteAlreadyDeleted,
			})
		}
		return res, nil
	}

	reapFn := opts.ReapWorktreeLeaseFn
	if reapFn == nil {
		reapFn = func(wtPath string) error {
			return defaultReapWorktreeLease(wtPath, opts.Getenv)
		}
	}

	for _, wt := range matching {
		res.WorktreePath = wt.Path
		if wt.Primary {
			res.Deferred = true
			res.DeferReason = CleanupDeferReasonPrimaryWorktree
			if !opts.SkipDuplicateDeferEvent {
				appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupDeferred, CleanupLedgerPayload{
					Branch:       branch,
					WorktreePath: wt.Path,
					PRNumber:     opts.PRNumber,
					Reason:       CleanupDeferReasonPrimaryWorktree,
					Owner:        owner,
					Repo:         repo,
				})
			}
			return res, nil
		}

		canonWT := canonicalPath(wt.Path)
		if canonCaller != "" && canonWT != "" && (canonCaller == canonWT || isSubpath(canonCaller, canonWT)) {
			res.Deferred = true
			res.DeferReason = CleanupDeferReasonActiveWorkdir
			if !opts.SkipDuplicateDeferEvent {
				appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupDeferred, CleanupLedgerPayload{
					Branch:       branch,
					WorktreePath: wt.Path,
					PRNumber:     opts.PRNumber,
					Reason:       CleanupDeferReasonActiveWorkdir,
					Owner:        owner,
					Repo:         repo,
				})
			}
			return res, nil
		}

		if hasActiveSignedWorktreeLease(wt.Path, opts) {
			res.Deferred = true
			res.DeferReason = CleanupDeferReasonActiveSignedLease
			if !opts.SkipDuplicateDeferEvent {
				appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupDeferred, CleanupLedgerPayload{
					Branch:       branch,
					WorktreePath: wt.Path,
					PRNumber:     opts.PRNumber,
					Reason:       CleanupDeferReasonActiveSignedLease,
					Owner:        owner,
					Repo:         repo,
				})
			}
			return res, nil
		}

		dirty, err := isGitWorktreeDirty(ctx, wt.Path)
		if err != nil || dirty {
			res.Deferred = true
			res.DeferReason = CleanupDeferReasonDirtyWorktree
			if !opts.SkipDuplicateDeferEvent {
				appendCleanupLedgerEventBestEffort(opts, ledger.EventCleanupDeferred, CleanupLedgerPayload{
					Branch:       branch,
					WorktreePath: wt.Path,
					PRNumber:     opts.PRNumber,
					Reason:       CleanupDeferReasonDirtyWorktree,
					Owner:        owner,
					Repo:         repo,
				})
			}
			return res, nil
		}

		if err := reapFn(wt.Path); err != nil {
			return res, fmt.Errorf("reap port lease for %q: %w", wt.Path, err)
		}

		if err := runGitSimple(ctx, workdir, "worktree", "remove", wt.Path); err != nil {
			return res, fmt.Errorf("git worktree remove %q: %w", wt.Path, err)
		}
		res.WorktreeRemoved = true

		if err := runGitSimple(ctx, workdir, "worktree", "prune"); err != nil {
			return res, fmt.Errorf("git worktree prune: %w", err)
		}

		appendCleanupLedgerEventBestEffort(opts, ledger.EventWorktreeCleaned, CleanupLedgerPayload{
			Branch:         branch,
			WorktreePath:   wt.Path,
			PRNumber:       opts.PRNumber,
			Owner:          owner,
			Repo:           repo,
			RemoteDeleted:  res.RemoteDeleted,
			AlreadyDeleted: res.RemoteAlreadyDeleted,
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
		appendCleanupLedgerEventBestEffort(opts, ledger.EventBranchDeleted, CleanupLedgerPayload{
			Branch:         branch,
			WorktreePath:   res.WorktreePath,
			PRNumber:       opts.PRNumber,
			Owner:          owner,
			Repo:           repo,
			RemoteDeleted:  res.RemoteDeleted,
			AlreadyDeleted: res.RemoteAlreadyDeleted,
		})
	}

	return res, nil
}

// SweepDeferredCleanups reads previously emitted CLEANUP_DEFERRED ledger events
// that have not yet been resolved by WORKTREE_CLEANED or BRANCH_DELETED, and
// re-runs safe local cleanup on each pending target.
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

	type deferredTarget struct {
		key     string
		payload CleanupLedgerPayload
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
			k := makeKey(normBranch, p.WorktreePath)
			delete(pending, k)
		case ledger.EventBranchDeleted:
			for k, item := range pending {
				if item.Branch == normBranch && (p.WorktreePath == "" || filepath.Clean(item.WorktreePath) == filepath.Clean(p.WorktreePath)) {
					delete(pending, k)
				}
			}
		}
	}

	targets := make([]deferredTarget, 0, len(pending))
	for _, k := range order {
		if p, ok := pending[k]; ok {
			targets = append(targets, deferredTarget{key: k, payload: p})
		}
	}

	var sweepRes SweepDeferredResult
	for _, t := range targets {
		if IsProtectedBranch(t.payload.Branch, opts.DefaultBranch) {
			continue
		}
		sweepRes.Checked++
		itemOpts := opts
		itemOpts.Branch = t.payload.Branch
		if itemOpts.Owner == "" {
			itemOpts.Owner = t.payload.Owner
		}
		if itemOpts.Repo == "" {
			itemOpts.Repo = t.payload.Repo
		}
		if itemOpts.PRNumber == 0 {
			itemOpts.PRNumber = t.payload.PRNumber
		}
		itemOpts.SkipRemote = true
		itemOpts.SkipDuplicateDeferEvent = true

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
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "worktree", "list", "--porcelain")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git worktree list --porcelain: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return ParseGitWorktreePorcelain(string(out)), nil
}

func isGitWorktreeDirty(ctx context.Context, worktreePath string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "status", "--porcelain")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return true, fmt.Errorf("git status --porcelain in %q: %w", worktreePath, err)
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func gitLocalBranchExists(ctx context.Context, workdir, branch string) (bool, error) {
	ref := "refs/heads/" + normalizeBranchName(branch)
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "show-ref", "--verify", "--quiet", ref)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git show-ref %q: %w", ref, err)
}

// deleteMergedLocalBranch deletes a local branch after a confirmed merge and
// protected-branch check. Squash-merged branches do not share commit ancestry
// with the base branch, so `git branch -d` rejects them; `-D` is used here
// exclusively after IsProtectedBranch and worktree cleanliness checks pass.
func deleteMergedLocalBranch(ctx context.Context, workdir, branch, defaultBranch string) error {
	norm := normalizeBranchName(branch)
	if IsProtectedBranch(norm, defaultBranch) {
		return fmt.Errorf("refusing to delete protected local branch %q", branch)
	}
	return runGitSimple(ctx, workdir, "branch", "-D", norm)
}

func runGitSimple(ctx context.Context, workdir string, args ...string) error {
	fullArgs := append([]string{"-C", workdir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultReapWorktreeLease(worktreePath string, getenv func(string) string) error {
	canonTarget := canonicalPath(worktreePath)
	if canonTarget == "" {
		return nil
	}
	leaseOpts := PortLeaseOptions{Getenv: getenv}
	leases, err := ListPortLeases(leaseOpts)
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.WorktreePath == "" {
			continue
		}
		if canonicalPath(l.WorktreePath) == canonTarget {
			if _, reapErr := ReapAndReleaseLease(PortLeaseOptions{
				Getenv:       getenv,
				WorktreePath: l.WorktreePath,
			}, l, nil); reapErr != nil {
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
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveCleanupLedgerDir(opts PostMergeCleanupOptions) string {
	if strings.TrimSpace(opts.LedgerDir) != "" {
		return strings.TrimSpace(opts.LedgerDir)
	}
	if strings.TrimSpace(opts.Workdir) != "" {
		return ResolveLedgerDir(opts.Workdir)
	}
	return ""
}

func appendCleanupLedgerEventBestEffort(opts PostMergeCleanupOptions, evType ledger.EventType, payload CleanupLedgerPayload) {
	ledgerDir := resolveCleanupLedgerDir(opts)
	if ledgerDir == "" {
		return
	}
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if err := os.MkdirAll(ledgerDir, 0o750); err != nil {
			return
		}
	}
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", opts.Workdir, EnvLedgerFsync, DefaultLedgerFsync, opts.Getenv))
	compactEvery := int(ResolveInt64Config(0, opts.Workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, opts.Getenv))
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
		Now:          opts.Now,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    evType,
		Session: opts.Session,
		Pane:    opts.Pane,
		TaskID:  opts.TaskID,
		Payload: rawPayload,
	})
}

// WorktreeLease binds a worktree path, holder, session, and branch to an
// HMAC-SHA256 signature using the host grant signing key.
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

// WorktreeLeaseOptions configures signed worktree lease issuance, verification, and listing.
type WorktreeLeaseOptions struct {
	Workdir      string
	GrantKeyPath string
	Getenv       func(string) string
	Now          func() time.Time
}

// WorktreeLeaseRequest specifies parameters for IssueWorktreeLease.
type WorktreeLeaseRequest struct {
	WorktreePath string
	Holder       string
	Session      string
	Branch       string
	TTL          time.Duration
}

func (o WorktreeLeaseOptions) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func canonicalWorktreeLeasePayload(lease WorktreeLease) ([]byte, error) {
	lease.Signature = ""
	return json.Marshal(lease)
}

func computeWorktreeLeaseMAC(key []byte, lease WorktreeLease) (string, error) {
	payload, err := canonicalWorktreeLeasePayload(lease)
	if err != nil {
		return "", fmt.Errorf("marshal worktree lease payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// IssueWorktreeLease creates and persists an HMAC-SHA256 signed WorktreeLease
// inside the target worktree (.bsq/worktree-lease.json) using the host grant key.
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
		Version:      WorktreeLeaseVersion,
		WorktreePath: canonWT,
		Holder:       holder,
		Session:      strings.TrimSpace(req.Session),
		Branch:       normalizeBranchName(req.Branch),
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(ttl).Format(time.RFC3339),
	}
	sig, err := computeWorktreeLeaseMAC(key, lease)
	if err != nil {
		return WorktreeLease{}, err
	}
	lease.Signature = sig

	encoded, err := json.MarshalIndent(lease, "", "  ")
	if err != nil {
		return WorktreeLease{}, fmt.Errorf("marshal worktree lease: %w", err)
	}
	encoded = append(encoded, '\n')

	leasePath := filepath.Join(canonWT, WorktreeLeaseRelPath)
	leaseDir := filepath.Dir(leasePath)
	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		return WorktreeLease{}, fmt.Errorf("create worktree lease dir %q: %w", leaseDir, err)
	}
	tmp, err := os.CreateTemp(leaseDir, ".worktree-lease-*.tmp")
	if err != nil {
		return WorktreeLease{}, fmt.Errorf("create temp worktree lease: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return WorktreeLease{}, fmt.Errorf("chmod temp worktree lease: %w", err)
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return WorktreeLease{}, fmt.Errorf("write temp worktree lease: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return WorktreeLease{}, fmt.Errorf("close temp worktree lease: %w", err)
	}
	if err := os.Rename(tmpName, leasePath); err != nil {
		return WorktreeLease{}, fmt.Errorf("install worktree lease %q: %w", leasePath, err)
	}
	cleanup = false
	if err := ensureEnvGitExclude(canonWT, WorktreeLeaseRelPath); err != nil {
		return WorktreeLease{}, fmt.Errorf("exclude worktree lease in git: %w", err)
	}
	return lease, nil
}

// VerifyWorktreeLease validates the lease schema, expiry against now, and
// HMAC-SHA256 signature using the host grant key.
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
	for _, rel := range []string{WorktreeLeaseRelPath, LegacyWorktreeLeaseRelPath} {
		p := filepath.Join(canonWT, rel)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove worktree lease %q: %w", p, err)
		}
	}
	return nil
}

func readSignedWorktreeLease(worktreePath string) (WorktreeLease, bool, error) {
	canonWT := canonicalPath(worktreePath)
	if canonWT == "" {
		return WorktreeLease{}, false, nil
	}
	for _, rel := range []string{WorktreeLeaseRelPath, LegacyWorktreeLeaseRelPath} {
		p := filepath.Join(canonWT, rel)
		data, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return WorktreeLease{}, false, err
		}
		var lease WorktreeLease
		if err := json.Unmarshal(data, &lease); err != nil {
			return WorktreeLease{}, false, err
		}
		return lease, true, nil
	}
	return WorktreeLease{}, false, nil
}

// ListActiveWorktreeLeases inspects all git worktrees in opts.Workdir and returns
// those holding a valid, unexpired signed WorktreeLease.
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
		lease, ok, err := readSignedWorktreeLease(wt.Path)
		if err != nil || !ok {
			continue
		}
		if canonicalPath(lease.WorktreePath) != canonicalPath(wt.Path) {
			continue
		}
		if err := VerifyWorktreeLease(opts, lease, now); err != nil {
			continue
		}
		active = append(active, lease)
	}
	return active, nil
}

func hasActiveSignedWorktreeLease(worktreePath string, opts PostMergeCleanupOptions) bool {
	lease, ok, err := readSignedWorktreeLease(worktreePath)
	if err != nil || !ok {
		return false
	}
	if canonicalPath(lease.WorktreePath) != canonicalPath(worktreePath) {
		return false
	}
	leaseOpts := WorktreeLeaseOptions{
		Workdir:      opts.Workdir,
		GrantKeyPath: opts.GrantKeyPath,
		Getenv:       opts.Getenv,
		Now:          opts.Now,
	}
	now := leaseOpts.now()
	return VerifyWorktreeLease(leaseOpts, lease, now) == nil
}

// ResolveCleanupThreshold resolves the worktree/branch count threshold from
// BSQ_CLEANUP_THRESHOLD -> .bsq.env/.flightdeck.env -> DefaultCleanupThreshold (20).
func ResolveCleanupThreshold(workdir string, getenv func(string) string) int {
	val := int(ResolveInt64Config(0, workdir, EnvCleanupThreshold, DefaultCleanupThreshold, getenv))
	if val <= 0 {
		return DefaultCleanupThreshold
	}
	return val
}

// CountWorktreesAndBranches returns the current number of git worktrees and
// local branches in repoDir.
func CountWorktreesAndBranches(repoDir string) (worktrees int, localBranches int, err error) {
	dir := strings.TrimSpace(repoDir)
	if dir == "" {
		return 0, 0, errors.New("repoDir is required")
	}
	wts, err := listGitWorktrees(context.Background(), dir)
	if err != nil {
		return 0, 0, err
	}
	cmd := exec.Command("git", "-C", dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0, 0, fmt.Errorf("git for-each-ref refs/heads: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	branchCount := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			branchCount++
		}
	}
	return len(wts), branchCount, nil
}

// CleanupThresholdPayload is the structured JSON payload emitted for
// CLEANUP_THRESHOLD_EXCEEDED ledger events.
type CleanupThresholdPayload struct {
	Worktrees     int    `json:"worktrees"`
	LocalBranches int    `json:"local_branches"`
	Threshold     int    `json:"threshold"`
	Owner         string `json:"owner,omitempty"`
	Repo          string `json:"repo,omitempty"`
}

// ThresholdSweepResult summarises EvaluateAndSweepThreshold execution.
type ThresholdSweepResult struct {
	Worktrees     int                      `json:"worktrees"`
	LocalBranches int                      `json:"local_branches"`
	Threshold     int                      `json:"threshold"`
	Exceeded      bool                     `json:"exceeded"`
	Sweep         SweepDeferredResult      `json:"sweep"`
	MergedCleaned []PostMergeCleanupResult `json:"merged_cleaned,omitempty"`
}

// EvaluateAndSweepThreshold checks current worktree and local branch counts
// against ResolveCleanupThreshold. When either count meets or exceeds the
// threshold, it emits CLEANUP_THRESHOLD_EXCEEDED to the ledger and sweeps
// unleased, clean, merged worktrees and branches.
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
		Worktrees:     wtCount,
		LocalBranches: branchCount,
		Threshold:     threshold,
		Exceeded:      wtCount >= threshold || branchCount >= threshold,
	}
	if !res.Exceeded {
		return res, nil
	}

	owner := strings.TrimSpace(opts.Owner)
	repo := strings.TrimSpace(opts.Repo)
	if (owner == "" || repo == "") && strings.TrimSpace(opts.Workdir) != "" {
		if ro, rr, rErr := ResolveGitHubRepo(opts.Workdir); rErr == nil {
			if owner == "" {
				owner = ro
			}
			if repo == "" {
				repo = rr
			}
		}
	}

	appendCleanupLedgerEventAnyBestEffort(opts, ledger.EventCleanupThresholdExceeded, CleanupThresholdPayload{
		Worktrees:     wtCount,
		LocalBranches: branchCount,
		Threshold:     threshold,
		Owner:         owner,
		Repo:          repo,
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

	mergedBranches, err := listMergedLocalBranches(ctx, opts.Workdir, opts.DefaultBranch)
	if err == nil {
		for _, b := range mergedBranches {
			if seenBranches[b] || IsProtectedBranch(b, opts.DefaultBranch) {
				continue
			}
			seenBranches[b] = true
			itemOpts := opts
			itemOpts.Branch = b
			itemOpts.SkipRemote = true
			itemOpts.SkipDuplicateDeferEvent = true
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
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "branch", "--merged", base, "--format=%(refname:short)")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git branch --merged %s: %w", base, err)
	}
	var branches []string
	for _, line := range strings.Split(string(out), "\n") {
		b := normalizeBranchName(line)
		if b != "" {
			branches = append(branches, b)
		}
	}
	return branches, nil
}

func appendCleanupLedgerEventAnyBestEffort(opts PostMergeCleanupOptions, evType ledger.EventType, payload any) {
	ledgerDir := resolveCleanupLedgerDir(opts)
	if ledgerDir == "" {
		return
	}
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if err := os.MkdirAll(ledgerDir, 0o750); err != nil {
			return
		}
	}
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", opts.Workdir, EnvLedgerFsync, DefaultLedgerFsync, opts.Getenv))
	compactEvery := int(ResolveInt64Config(0, opts.Workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, opts.Getenv))
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
		Now:          opts.Now,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    evType,
		Session: opts.Session,
		Pane:    opts.Pane,
		TaskID:  opts.TaskID,
		Payload: rawPayload,
	})
}
