package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

// GCOptions configures RunGC for lease-aware, fail-closed branch and worktree garbage collection.
type GCOptions struct {
	Workdir           string
	CallerWorkdir     string
	DefaultBranch     string
	Owner             string
	Repo              string
	PortStateDir      string
	GrantKeyPath      string
	DryRun            bool
	SkipRemotePRCheck bool
	GHClient          *gh.GHClient
	OpenPRBranchesFn  func(ctx context.Context) (map[string]bool, error)
	MergedPRHeadFn    func(ctx context.Context, branch string) (merged bool, headSHA string, err error)
	PGIDAlive         func(pgid int) bool
	Getenv            func(string) string
	Now               func() time.Time
}

// GCItemResult records the disposition of a single worktree or local branch inspected by RunGC.
type GCItemResult struct {
	Kind   string `json:"kind"`
	Path   string `json:"path,omitempty"`
	Branch string `json:"branch,omitempty"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
}

// GCResult summarises a RunGC pass.
type GCResult struct {
	Workdir          string         `json:"workdir"`
	DefaultBranch    string         `json:"default_branch"`
	DryRun           bool           `json:"dry_run"`
	WorktreesChecked int            `json:"worktrees_checked"`
	WorktreesRemoved int            `json:"worktrees_removed"`
	BranchesChecked  int            `json:"branches_checked"`
	BranchesDeleted  int            `json:"branches_deleted"`
	Skipped          int            `json:"skipped"`
	Items            []GCItemResult `json:"items,omitempty"`
	Warnings         []string       `json:"warnings,omitempty"`
}

// RunGC performs deterministic, strictly fail-closed garbage collection of stale local branches
// and orphaned worktrees. A worktree or branch is only removed when:
//  1. All WorktreeGrant, signed WorktreeLease, and port leases are expired/released and 0 live PGIDs remain.
//  2. It is not the primary/default branch, not checked out in an active worktree, and has no open GitHub PR.
//  3. It has zero uncommitted dirty files, zero unpushed local commits, and is verified merged
//     (git ancestry into defaultBranch OR GitHub PR state == MERGED at the local tip).
func RunGC(ctx context.Context, opts GCOptions) (GCResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	workdir := resolveWorkdir(opts.Workdir)
	res := GCResult{Workdir: workdir, DryRun: opts.DryRun}

	topOut, err := bsq.RunGitOutput(ctx, workdir, "rev-parse", "--show-toplevel")
	if err != nil {
		return res, fmt.Errorf("resolve git repository at %q: %w", workdir, err)
	}
	if top := strings.TrimSpace(topOut); top != "" {
		workdir = top
		res.Workdir = workdir
	}

	defaultBranch := resolveGCDefaultBranch(ctx, workdir, opts.DefaultBranch)
	res.DefaultBranch = defaultBranch
	owner, repo := resolveOwnerRepo(opts.Owner, opts.Repo, workdir)

	openPRs, err := fetchOpenPRBranches(ctx, workdir, owner, repo, opts)
	if err != nil {
		return res, fmt.Errorf("check open PRs (fail-closed): %w", err)
	}

	portOpts := PortLeaseOptions{
		StateDir:  opts.PortStateDir,
		Getenv:    getenv,
		PGIDAlive: opts.PGIDAlive,
	}
	portLeases, err := ListPortLeases(portOpts)
	if err != nil {
		return res, fmt.Errorf("list port leases (fail-closed): %w", err)
	}

	worktrees, err := listGitWorktrees(ctx, workdir)
	if err != nil {
		return res, fmt.Errorf("list git worktrees: %w", err)
	}
	canonCaller := canonicalPath(resolveWorkdir(opts.CallerWorkdir))
	pgidAliveFn := opts.PGIDAlive
	if pgidAliveFn == nil {
		pgidAliveFn = func(pgid int) bool {
			return pgid > 1 && syscall.Kill(-pgid, 0) != syscall.ESRCH
		}
	}

	activeCheckedOut := make(map[string]bool)
	for _, wt := range worktrees {
		res.WorktreesChecked++
		skipReason := evaluateWorktreeGC(ctx, workdir, defaultBranch, owner, repo, canonCaller, wt, portLeases, openPRs, pgidAliveFn, opts, now)
		if skipReason != "" {
			res.Skipped++
			if wt.Branch != "" {
				activeCheckedOut[wt.Branch] = true
			}
			res.Items = append(res.Items, GCItemResult{
				Kind:   "worktree",
				Path:   wt.Path,
				Branch: wt.Branch,
				Action: "skipped",
				Reason: skipReason,
			})
			continue
		}

		if opts.DryRun {
			res.Items = append(res.Items, GCItemResult{
				Kind:   "worktree",
				Path:   wt.Path,
				Branch: wt.Branch,
				Action: "would_remove",
			})
			continue
		}

		if err := releaseDeadWorktreePortLeases(portOpts, portLeases, wt.Path); err != nil {
			res.Skipped++
			if wt.Branch != "" {
				activeCheckedOut[wt.Branch] = true
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("worktree %s: release port lease: %v", wt.Path, err))
			res.Items = append(res.Items, GCItemResult{
				Kind:   "worktree",
				Path:   wt.Path,
				Branch: wt.Branch,
				Action: "skipped",
				Reason: "port_lease_release_failed",
			})
			continue
		}
		if _, err := bsq.RunGitOutput(ctx, workdir, "worktree", "remove", wt.Path); err != nil {
			res.Skipped++
			if wt.Branch != "" {
				activeCheckedOut[wt.Branch] = true
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("worktree %s: %v", wt.Path, err))
			res.Items = append(res.Items, GCItemResult{
				Kind:   "worktree",
				Path:   wt.Path,
				Branch: wt.Branch,
				Action: "skipped",
				Reason: "worktree_remove_failed",
			})
			continue
		}
		_, _ = bsq.RunGitOutput(ctx, workdir, "worktree", "prune")
		res.WorktreesRemoved++
		res.Items = append(res.Items, GCItemResult{
			Kind:   "worktree",
			Path:   wt.Path,
			Branch: wt.Branch,
			Action: "removed",
		})
	}

	branches, err := listAllLocalBranches(ctx, workdir)
	if err != nil {
		return res, fmt.Errorf("list local branches: %w", err)
	}
	for _, branch := range branches {
		res.BranchesChecked++
		if IsProtectedBranch(branch, defaultBranch) {
			res.Skipped++
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "skipped", Reason: "protected_branch"})
			continue
		}
		if activeCheckedOut[branch] {
			res.Skipped++
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "skipped", Reason: "checked_out_in_worktree"})
			continue
		}
		if openPRs[branch] {
			res.Skipped++
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "skipped", Reason: "open_pr"})
			continue
		}
		if reason := checkBranchSafeToDelete(ctx, workdir, branch, defaultBranch, owner, repo, opts); reason != "" {
			res.Skipped++
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "skipped", Reason: reason})
			continue
		}
		if opts.DryRun {
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "would_remove"})
			continue
		}
		if err := deleteMergedLocalBranch(ctx, workdir, branch, defaultBranch); err != nil {
			res.Skipped++
			res.Warnings = append(res.Warnings, fmt.Sprintf("branch %s: %v", branch, err))
			res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "skipped", Reason: "branch_delete_failed"})
			continue
		}
		res.BranchesDeleted++
		res.Items = append(res.Items, GCItemResult{Kind: "branch", Branch: branch, Action: "removed"})
	}

	return res, nil
}

func evaluateWorktreeGC(
	ctx context.Context,
	workdir, defaultBranch, owner, repo, canonCaller string,
	wt GitWorktreeInfo,
	portLeases []PortLease,
	openPRs map[string]bool,
	pgidAlive func(int) bool,
	opts GCOptions,
	now time.Time,
) string {
	if wt.Primary {
		return CleanupDeferReasonPrimaryWorktree
	}
	canonWT := canonicalPath(wt.Path)
	if canonCaller != "" && canonWT != "" && (canonCaller == canonWT || isSubpath(canonCaller, canonWT)) {
		return CleanupDeferReasonActiveWorkdir
	}
	if wt.Locked {
		return "locked_worktree"
	}
	if wt.Branch != "" {
		if IsProtectedBranch(wt.Branch, defaultBranch) {
			return "protected_branch"
		}
		if openPRs[wt.Branch] {
			return "open_pr"
		}
	}

	// 1. Lease expiry: WorktreeLease, WorktreeGrant, and PortLease PGIDs.
	leaseOpts := WorktreeLeaseOptions{Workdir: workdir, GrantKeyPath: opts.GrantKeyPath, Getenv: opts.Getenv, Now: func() time.Time { return now }}
	if _, active := verifyWorktreeLeaseAt(leaseOpts, wt.Path, now); active {
		return CleanupDeferReasonActiveSignedLease
	}
	if active, reason := hasActiveWorktreeGrant(wt.Path, now); active {
		return reason
	}
	for _, l := range portLeases {
		if l.WorktreePath != "" && canonicalPath(l.WorktreePath) == canonWT {
			if l.PGID > 1 && pgidAlive(l.PGID) {
				return "active_port_lease"
			}
		}
	}

	// 2. Unmerged-work & dirty-worktree protection (strictly fail-closed).
	if !wt.Prunable {
		if dirty, err := isGitWorktreeDirty(ctx, wt.Path); err != nil || dirty {
			return CleanupDeferReasonDirtyWorktree
		}
	}
	if wt.Branch != "" {
		if reason := checkBranchSafeToDelete(ctx, workdir, wt.Branch, defaultBranch, owner, repo, opts); reason != "" {
			return reason
		}
	} else if !wt.Prunable && wt.Head != "" {
		if !isCommitAncestor(ctx, workdir, wt.Head, "refs/heads/"+defaultBranch) {
			return "unmerged_detached_head"
		}
	}
	return ""
}

func hasActiveWorktreeGrant(wtPath string, now time.Time) (bool, string) {
	canonWT := canonicalPath(wtPath)
	if canonWT == "" {
		return false, ""
	}
	grantPath := filepath.Join(canonWT, policy.WorktreeGrantRelPath)
	data, err := os.ReadFile(grantPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, ""
		}
		return true, "unreadable_worktree_grant"
	}
	var g policy.WorktreeGrant
	if err := json.Unmarshal(data, &g); err != nil {
		return true, "invalid_worktree_grant"
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(g.ExpiresAt))
	if err != nil {
		return true, "invalid_grant_expiry"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !now.UTC().After(expiresAt.UTC()) {
		return true, "active_worktree_grant"
	}
	return false, ""
}

func releaseDeadWorktreePortLeases(portOpts PortLeaseOptions, leases []PortLease, wtPath string) error {
	canonWT := canonicalPath(wtPath)
	if canonWT == "" {
		return nil
	}
	for _, l := range leases {
		if l.WorktreePath != "" && canonicalPath(l.WorktreePath) == canonWT {
			return ReleasePortLeaseByWorktree(portOpts, l.WorktreePath)
		}
	}
	return nil
}

func resolveGCDefaultBranch(ctx context.Context, workdir, explicit string) string {
	if b := normalizeBranchName(explicit); b != "" {
		return b
	}
	if out, err := bsq.RunGitOutput(ctx, workdir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		b := strings.TrimPrefix(strings.TrimSpace(out), "origin/")
		if b != "" {
			return b
		}
	}
	for _, candidate := range []string{"main", "master"} {
		if ok, err := gitLocalBranchExists(ctx, workdir, candidate); err == nil && ok {
			return candidate
		}
	}
	return "main"
}

func listAllLocalBranches(ctx context.Context, workdir string) ([]string, error) {
	out, err := bsq.RunGitOutput(ctx, workdir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		if b := normalizeBranchName(line); b != "" {
			branches = append(branches, b)
		}
	}
	return branches, nil
}

func isCommitAncestor(ctx context.Context, workdir, commitRef, targetRef string) bool {
	err := exec.CommandContext(ctx, "git", "-C", workdir, "merge-base", "--is-ancestor", commitRef, targetRef).Run()
	return err == nil
}

func checkBranchSafeToDelete(ctx context.Context, workdir, branch, defaultBranch, owner, repo string, opts GCOptions) string {
	localRef := "refs/heads/" + normalizeBranchName(branch)
	localTipOut, err := bsq.RunGitOutput(ctx, workdir, "rev-parse", "--verify", localRef)
	if err != nil {
		return "unresolvable_branch"
	}
	localTip := strings.TrimSpace(localTipOut)

	// Guard against unpushed local commits when a remote tracking branch or origin/<branch> exists.
	if upstreamOut, err := bsq.RunGitOutput(ctx, workdir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", branch+"@{upstream}"); err == nil {
		upstream := strings.TrimSpace(upstreamOut)
		if upstream != "" && hasUnpushedCommits(ctx, workdir, upstream, localRef) {
			return "unpushed_commits"
		}
	} else {
		remoteRef := "refs/remotes/origin/" + normalizeBranchName(branch)
		if exec.CommandContext(ctx, "git", "-C", workdir, "show-ref", "--verify", "--quiet", remoteRef).Run() == nil {
			if hasUnpushedCommits(ctx, workdir, remoteRef, localRef) {
				return "unpushed_commits"
			}
		}
	}

	baseRef := "refs/heads/" + normalizeBranchName(defaultBranch)
	if isCommitAncestor(ctx, workdir, localRef, baseRef) {
		return ""
	}

	// Not a git ancestor (e.g. squash-merged on GitHub): verify PR state == MERGED and no newer local commits.
	merged, prHeadSHA, err := checkMergedPRForBranch(ctx, workdir, owner, repo, branch, opts)
	if err != nil {
		return "pr_check_failed"
	}
	if !merged {
		return "unmerged_branch"
	}
	if prHeadSHA != "" && localTip != prHeadSHA && !isCommitAncestor(ctx, workdir, localTip, prHeadSHA) {
		return "unpushed_commits_after_merge"
	}
	return ""
}

func hasUnpushedCommits(ctx context.Context, workdir, upstreamRef, localRef string) bool {
	out, err := bsq.RunGitOutput(ctx, workdir, "rev-list", "--count", upstreamRef+".."+localRef)
	if err != nil {
		return true // fail-closed
	}
	return strings.TrimSpace(out) != "0"
}

func fetchOpenPRBranches(ctx context.Context, workdir, owner, repo string, opts GCOptions) (map[string]bool, error) {
	if opts.OpenPRBranchesFn != nil {
		return opts.OpenPRBranchesFn(ctx)
	}
	if opts.SkipRemotePRCheck || (opts.GHClient == nil && (owner == "" || repo == "")) {
		return map[string]bool{}, nil
	}
	if opts.GHClient != nil && owner != "" && repo != "" {
		var prs []struct {
			Head struct {
				Ref string `json:"ref"`
			} `json:"head"`
		}
		path := fmt.Sprintf("/repos/%s/%s/pulls?state=open&per_page=100", url.PathEscape(owner), url.PathEscape(repo))
		if err := opts.GHClient.DoJSON(ctx, "GET", path, nil, &prs); err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(prs))
		for _, pr := range prs {
			if ref := normalizeBranchName(pr.Head.Ref); ref != "" {
				out[ref] = true
			}
		}
		return out, nil
	}
	raw, err := gh.RunGHOutput(ctx, gh.GHExecOptions{Workdir: workdir, Repos: []string{owner + "/" + repo}}, "pr", "list", "--state", "open", "--json", "headRefName", "--limit", "100")
	if err != nil {
		return nil, err
	}
	var prs []struct {
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal([]byte(raw), &prs); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(prs))
	for _, pr := range prs {
		if ref := normalizeBranchName(pr.HeadRefName); ref != "" {
			out[ref] = true
		}
	}
	return out, nil
}

func checkMergedPRForBranch(ctx context.Context, workdir, owner, repo, branch string, opts GCOptions) (bool, string, error) {
	if opts.MergedPRHeadFn != nil {
		return opts.MergedPRHeadFn(ctx, branch)
	}
	if opts.SkipRemotePRCheck || (opts.GHClient == nil && (owner == "" || repo == "")) {
		return false, "", nil
	}
	if opts.GHClient != nil && owner != "" && repo != "" {
		var prs []struct {
			MergedAt *string `json:"merged_at"`
			Head     struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		q := fmt.Sprintf("/repos/%s/%s/pulls?state=closed&head=%s:%s&per_page=5",
			url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(owner), url.QueryEscape(branch))
		if err := opts.GHClient.DoJSON(ctx, "GET", q, nil, &prs); err != nil {
			return false, "", err
		}
		for _, pr := range prs {
			if pr.MergedAt != nil && strings.TrimSpace(*pr.MergedAt) != "" {
				return true, strings.TrimSpace(pr.Head.SHA), nil
			}
		}
		return false, "", nil
	}
	raw, err := gh.RunGHOutput(ctx, gh.GHExecOptions{Workdir: workdir, Repos: []string{owner + "/" + repo}},
		"pr", "list", "--state", "merged", "--head", branch, "--json", "state,headRefOid", "--limit", "5")
	if err != nil {
		return false, "", err
	}
	var prs []struct {
		State       string `json:"state"`
		HeadRefOid  string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(raw), &prs); err != nil {
		return false, "", err
	}
	for _, pr := range prs {
		if strings.EqualFold(strings.TrimSpace(pr.State), "MERGED") {
			return true, strings.TrimSpace(pr.HeadRefOid), nil
		}
	}
	return false, "", nil
}

// RenderGCSummary formats a concise human-readable summary of a RunGC result.
func RenderGCSummary(res GCResult) string {
	var b strings.Builder
	prefix := ""
	if res.DryRun {
		prefix = "[dry-run] "
	}
	fmt.Fprintf(&b, "%sGC %s (default=%s): worktrees checked=%d removed=%d, branches checked=%d deleted=%d, skipped=%d\n",
		prefix, res.Workdir, res.DefaultBranch,
		res.WorktreesChecked, res.WorktreesRemoved,
		res.BranchesChecked, res.BranchesDeleted, res.Skipped)
	for _, item := range res.Items {
		if item.Action == "skipped" {
			continue
		}
		target := cmp.Or(item.Path, item.Branch)
		fmt.Fprintf(&b, "  - %s %s (%s)\n", item.Action, item.Kind, target)
	}
	return b.String()
}
