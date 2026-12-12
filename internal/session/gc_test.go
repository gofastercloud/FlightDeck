package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func runGCGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initGCTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGCGitTest(t, dir, "init", "-b", "main")
	runGCGitTest(t, dir, "config", "user.name", "Test User")
	runGCGitTest(t, dir, "config", "user.email", "test@example.com")
	runGCGitTest(t, dir, "config", "commit.gpgsign", "false")
	runGCGitTest(t, dir, "config", "tag.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, dir, "add", "README.md")
	runGCGitTest(t, dir, "commit", "-m", "initial commit")
	return dir
}

func addTestWorktree(t *testing.T, repo, wtDir, branch string, create bool) {
	t.Helper()
	args := []string{"worktree", "add"}
	if create {
		args = append(args, "-b", branch, wtDir)
	} else {
		args = append(args, wtDir, branch)
	}
	runGCGitTest(t, repo, args...)
}

func TestRunGC_FailClosedProtectionsAndSafeReap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initGCTestRepo(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	portStateDir := t.TempDir()

	// 1. Merged branch with clean worktree and dead port lease -> MUST BE REAPED.
	wtMerged := filepath.Join(t.TempDir(), "wt-merged")
	addTestWorktree(t, repo, wtMerged, "feat/merged", true)
	if err := os.WriteFile(filepath.Join(wtMerged, "merged.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, wtMerged, "add", "merged.txt")
	runGCGitTest(t, wtMerged, "commit", "-m", "merged work")
	runGCGitTest(t, repo, "merge", "--no-ff", "feat/merged", "-m", "merge feat/merged")

	// Install an expired WorktreeGrant + a dead PortLease on wtMerged.
	expiredGrant := policy.WorktreeGrant{
		Version:   policy.WorktreeGrantVersion,
		ExpiresAt: now.Add(-1 * time.Hour).Format(time.RFC3339),
	}
	grantBytes, _ := json.Marshal(expiredGrant)
	if err := os.MkdirAll(filepath.Join(wtMerged, ".bsq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtMerged, policy.WorktreeGrantRelPath), grantBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bsq.EnsureGitInfoExcludeOptional(wtMerged, policy.WorktreeGrantRelPath); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquirePortLease(PortLeaseOptions{
		Session: "BS-merged", WorktreePath: wtMerged, StateDir: portStateDir, ScratchRoot: t.TempDir(),
		PID: 99999, PGID: 44444, Now: func() time.Time { return now },
		PGIDAlive: func(int) bool { return false }, ProbePort: func(int) error { return nil },
	}); err != nil {
		t.Fatalf("AcquirePortLease wtMerged: %v", err)
	}

	// 2. Dirty worktree on a merged branch -> MUST BE KEPT.
	wtDirty := filepath.Join(t.TempDir(), "wt-dirty")
	addTestWorktree(t, repo, wtDirty, "feat/dirty", true)
	if err := os.WriteFile(filepath.Join(wtDirty, "untracked.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Unmerged commits branch (no worktree) -> MUST BE KEPT.
	runGCGitTest(t, repo, "checkout", "-b", "feat/unmerged")
	if err := os.WriteFile(filepath.Join(repo, "unmerged.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, repo, "add", "unmerged.txt")
	runGCGitTest(t, repo, "commit", "-m", "unmerged commit")
	runGCGitTest(t, repo, "checkout", "main")

	// 4. Open PR branch (even though merged in git) -> MUST BE KEPT.
	runGCGitTest(t, repo, "branch", "feat/open-pr", "main")

	// 5. Active WorktreeGrant (unexpired) on a merged worktree -> MUST BE KEPT.
	wtActiveGrant := filepath.Join(t.TempDir(), "wt-active-grant")
	addTestWorktree(t, repo, wtActiveGrant, "feat/active-grant", true)
	activeGrant := policy.WorktreeGrant{
		Version:   policy.WorktreeGrantVersion,
		ExpiresAt: now.Add(1 * time.Hour).Format(time.RFC3339),
	}
	activeGrantBytes, _ := json.Marshal(activeGrant)
	if err := os.MkdirAll(filepath.Join(wtActiveGrant, ".bsq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtActiveGrant, policy.WorktreeGrantRelPath), activeGrantBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 6. Live PortLease PGID on a merged worktree -> MUST BE KEPT.
	wtLivePort := filepath.Join(t.TempDir(), "wt-live-port")
	addTestWorktree(t, repo, wtLivePort, "feat/live-port", true)
	if _, err := AcquirePortLease(PortLeaseOptions{
		Session: "BS-live", WorktreePath: wtLivePort, StateDir: portStateDir, ScratchRoot: t.TempDir(),
		PID: 88888, PGID: 55555, Now: func() time.Time { return now },
		PGIDAlive: func(pgid int) bool { return pgid == 55555 }, ProbePort: func(int) error { return nil },
	}); err != nil {
		t.Fatalf("AcquirePortLease wtLivePort: %v", err)
	}

	// 7. Squash-merged branch: PR state == MERGED at local tip -> MUST BE REAPED.
	runGCGitTest(t, repo, "checkout", "-b", "feat/squash-merged")
	if err := os.WriteFile(filepath.Join(repo, "squash.txt"), []byte("squash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, repo, "add", "squash.txt")
	runGCGitTest(t, repo, "commit", "-m", "squash commit")
	squashTip := runGCGitTest(t, repo, "rev-parse", "HEAD")
	runGCGitTest(t, repo, "checkout", "main")

	// 8. Squash-merged branch WITH extra unpushed local commit after PR head -> MUST BE KEPT.
	runGCGitTest(t, repo, "checkout", "-b", "feat/squash-ahead")
	if err := os.WriteFile(filepath.Join(repo, "ahead1.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, repo, "add", "ahead1.txt")
	runGCGitTest(t, repo, "commit", "-m", "pr commit")
	squashAheadPRHead := runGCGitTest(t, repo, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "ahead2.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGCGitTest(t, repo, "add", "ahead2.txt")
	runGCGitTest(t, repo, "commit", "-m", "extra local commit after merge")
	runGCGitTest(t, repo, "checkout", "main")

	gcOpts := GCOptions{
		Workdir:      repo,
		PortStateDir: portStateDir,
		Now:          func() time.Time { return now },
		PGIDAlive:    func(pgid int) bool { return pgid == 55555 },
		OpenPRBranchesFn: func(context.Context) (map[string]bool, error) {
			return map[string]bool{"feat/open-pr": true}, nil
		},
		MergedPRHeadFn: func(_ context.Context, branch string) (bool, string, error) {
			switch branch {
			case "feat/squash-merged":
				return true, squashTip, nil
			case "feat/squash-ahead":
				return true, squashAheadPRHead, nil
			default:
				return false, "", nil
			}
		},
	}

	// Dry-run first: must NOT delete anything.
	dryOpts := gcOpts
	dryOpts.DryRun = true
	dryRes, err := RunGC(ctx, dryOpts)
	if err != nil {
		t.Fatalf("RunGC dry-run: %v", err)
	}
	if dryRes.WorktreesRemoved != 0 || dryRes.BranchesDeleted != 0 {
		t.Fatalf("dry-run mutated repo: %+v", dryRes)
	}
	if _, err := os.Stat(wtMerged); err != nil {
		t.Fatalf("dry-run removed worktree %q: %v", wtMerged, err)
	}

	// Real GC pass.
	res, err := RunGC(ctx, gcOpts)
	if err != nil {
		t.Fatalf("RunGC: %v", err)
	}
	if res.WorktreesRemoved != 1 {
		t.Fatalf("WorktreesRemoved = %d, want 1 (%+v)", res.WorktreesRemoved, res)
	}
	if res.BranchesDeleted != 2 {
		t.Fatalf("BranchesDeleted = %d, want 2 (feat/merged + feat/squash-merged) (%+v)", res.BranchesDeleted, res)
	}

	if _, err := os.Stat(wtMerged); !os.IsNotExist(err) {
		t.Fatalf("expected wtMerged %q to be removed", wtMerged)
	}
	for _, keptWT := range []string{wtDirty, wtActiveGrant, wtLivePort} {
		if _, err := os.Stat(keptWT); err != nil {
			t.Fatalf("expected protected worktree %q to remain: %v", keptWT, err)
		}
	}
	for _, keptBranch := range []string{"main", "feat/dirty", "feat/unmerged", "feat/open-pr", "feat/active-grant", "feat/live-port", "feat/squash-ahead"} {
		ok, err := gitLocalBranchExists(ctx, repo, keptBranch)
		if err != nil || !ok {
			t.Fatalf("expected protected branch %q to exist (ok=%v err=%v)", keptBranch, ok, err)
		}
	}
	for _, deletedBranch := range []string{"feat/merged", "feat/squash-merged"} {
		ok, err := gitLocalBranchExists(ctx, repo, deletedBranch)
		if err != nil || ok {
			t.Fatalf("expected branch %q to be deleted (ok=%v err=%v)", deletedBranch, ok, err)
		}
	}

	// Fail-closed when OpenPRBranchesFn errors.
	failOpts := gcOpts
	failOpts.OpenPRBranchesFn = func(context.Context) (map[string]bool, error) {
		return nil, errors.New("github unreachable")
	}
	if _, err := RunGC(ctx, failOpts); err == nil {
		t.Fatal("expected RunGC to fail-closed when OpenPRBranchesFn errors")
	}
}
