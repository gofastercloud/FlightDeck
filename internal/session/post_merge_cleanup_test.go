package session

import (
	"context"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestIsProtectedBranch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		branch        string
		defaultBranch string
		want          bool
	}{
		{"", "", true},
		{"   ", "", true},
		{"main", "", true},
		{"MAIN", "", true},
		{"refs/heads/main", "", true},
		{"REFS/HEADS/MAIN", "", true},
		{"master", "", true},
		{"refs/heads/master", "", true},
		{"HEAD", "", true},
		{"head", "", true},
		{"develop", "develop", true},
		{"refs/heads/develop", "DEVELOP", true},
		{"trunk", "refs/heads/trunk", true},
		{"feat/my-branch", "main", false},
		{"fix/main-bug", "main", false},
		{"release/v1", "main", false},
	}

	for _, tc := range cases {
		if got := IsProtectedBranch(tc.branch, tc.defaultBranch); got != tc.want {
			t.Errorf("IsProtectedBranch(%q, %q) = %v, want %v", tc.branch, tc.defaultBranch, got, tc.want)
		}
	}
}

func TestParseGitWorktreePorcelain(t *testing.T) {
	t.Parallel()
	raw := `worktree /repo/main
HEAD 1111111111111111111111111111111111111111
branch refs/heads/main

worktree /repo/wt-feat
HEAD 2222222222222222222222222222222222222222
branch refs/heads/feat/test
locked reason

worktree /repo/wt-detached
HEAD 3333333333333333333333333333333333333333
detached
prunable gitdir file points to non-existent location
`
	wts := ParseGitWorktreePorcelain(raw)
	if len(wts) != 3 {
		t.Fatalf("len(wts) = %d, want 3", len(wts))
	}
	if !wts[0].Primary || wts[0].Path != "/repo/main" || wts[0].Branch != "main" {
		t.Fatalf("unexpected primary worktree: %+v", wts[0])
	}
	if wts[1].Primary || wts[1].Branch != "feat/test" || !wts[1].Locked {
		t.Fatalf("unexpected second worktree: %+v", wts[1])
	}
	if wts[2].Primary || !wts[2].Detached || !wts[2].Prunable {
		t.Fatalf("unexpected third worktree: %+v", wts[2])
	}
}

func TestDeleteRemoteBranch_HTTP(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var seenMethod, seenPath, seenAuth string
	var statusToReturn int
	var bodyToReturn string
	var requests int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		w.WriteHeader(statusToReturn)
		_, _ = w.Write([]byte(bodyToReturn))
	}))
	defer srv.Close()

	client := gh.NewGHClient(srv.URL, gh.StaticTokenProvider{Bearer: "secret-tok"}, srv.Client())
	ctx := context.Background()

	// 1. Protected branches must be rejected without any HTTP call.
	for _, protected := range []string{"main", "master", "HEAD", "", "refs/heads/main", "custom-default"} {
		_, err := gh.DeleteRemoteBranch(ctx, client, "o", "r", protected, "custom-default")
		if err == nil {
			t.Fatalf("expected protected branch %q to be rejected", protected)
		}
	}
	if requests != 0 {
		t.Fatalf("expected 0 HTTP requests for protected branches, got %d", requests)
	}

	// 2. 204 No Content with slash branch.
	statusToReturn = http.StatusNoContent
	bodyToReturn = ""
	res, err := gh.DeleteRemoteBranch(ctx, client, "owner", "repo", "feat/my-branch", "main")
	if err != nil {
		t.Fatalf("DeleteRemoteBranch 204 error: %v", err)
	}
	if !res.Deleted || res.AlreadyDeleted {
		t.Fatalf("unexpected 204 result: %+v", res)
	}
	if seenMethod != http.MethodDelete {
		t.Fatalf("method = %q, want DELETE", seenMethod)
	}
	if seenPath != "/repos/owner/repo/git/refs/heads/feat/my-branch" {
		t.Fatalf("path = %q, want /repos/owner/repo/git/refs/heads/feat/my-branch", seenPath)
	}
	if seenAuth != "Bearer secret-tok" {
		t.Fatalf("Authorization = %q, want Bearer secret-tok", seenAuth)
	}

	// 3. 404 Not Found -> AlreadyDeleted: true, nil error.
	statusToReturn = http.StatusNotFound
	bodyToReturn = `{"message":"Not Found"}`
	res, err = client.DeleteRemoteBranch(ctx, "owner", "repo", "feat/gone")
	if err != nil {
		t.Fatalf("DeleteRemoteBranch 404 error: %v", err)
	}
	if res.Deleted || !res.AlreadyDeleted {
		t.Fatalf("unexpected 404 result: %+v", res)
	}

	// 4. 422 Reference does not exist -> AlreadyDeleted: true, nil error.
	statusToReturn = http.StatusUnprocessableEntity
	bodyToReturn = `{"message":"Reference does not exist"}`
	res, err = client.DeleteRemoteBranch(ctx, "owner", "repo", "feat/already-gone")
	if err != nil {
		t.Fatalf("DeleteRemoteBranch 422 error: %v", err)
	}
	if res.Deleted || !res.AlreadyDeleted {
		t.Fatalf("unexpected 422 result: %+v", res)
	}

	// 5. 422 other error -> returns error.
	statusToReturn = http.StatusUnprocessableEntity
	bodyToReturn = `{"message":"Validation Failed"}`
	if _, err := client.DeleteRemoteBranch(ctx, "owner", "repo", "feat/bad"); err == nil {
		t.Fatal("expected error for non-missing 422 response")
	}
}

func initCleanupTestGitRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}
	runGitTest(t, repoDir, "init", "-b", "main")
	runGitTest(t, repoDir, "config", "user.name", "Test User")
	runGitTest(t, repoDir, "config", "user.email", "test@example.com")

	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitTest(t, repoDir, "add", "README.md")
	runGitTest(t, repoDir, "commit", "-m", "initial commit")
	return repoDir
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func addSquashMergedWorktree(t *testing.T, repoDir, branch, wtPath string) {
	t.Helper()
	runGitTest(t, repoDir, "worktree", "add", "-b", branch, wtPath, "main")
	runGitTest(t, wtPath, "config", "user.name", "Test User")
	runGitTest(t, wtPath, "config", "user.email", "test@example.com")

	featFile := filepath.Join(wtPath, strings.ReplaceAll(branch, "/", "_")+".txt")
	if err := os.WriteFile(featFile, []byte("feature work for "+branch+"\n"), 0o644); err != nil {
		t.Fatalf("write feature file: %v", err)
	}
	runGitTest(t, wtPath, "add", ".")
	runGitTest(t, wtPath, "commit", "-m", "feat: add feature")

	// Simulate squash merge on main (different commit SHA, so git branch -d would fail).
	runGitTest(t, repoDir, "merge", "--squash", branch)
	runGitTest(t, repoDir, "commit", "-m", "feat: squash merge")
}

func readLedgerEvents(t *testing.T, ledgerDir string) []ledger.Envelope {
	t.Helper()
	store, _, err := ledger.Open(ledger.Options{Dir: ledgerDir, DisableAutoCompact: true})
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	defer func() { _ = store.Close() }()
	evs, _, err := store.ReadAll()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return evs
}

func TestCleanupMergedBranch_CleanWorktreeAndPortLease(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	wtPath := filepath.Join(t.TempDir(), "wt-clean")
	branch := "feat/clean-wt"
	addSquashMergedWorktree(t, repoDir, branch, wtPath)

	xdgStateHome := filepath.Join(t.TempDir(), "xdg-state")
	stateDir := filepath.Join(xdgStateHome, "bsq")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	getenv := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdgStateHome
		case bsq.EnvScratchRoot:
			return scratchRoot
		default:
			return os.Getenv(k)
		}
	}

	lease, err := AcquirePortLease(PortLeaseOptions{
		Session:      "BS-test",
		WorktreePath: wtPath,
		PGID:         999999, // non-existent PGID for safe test reaping
		StateDir:     stateDir,
		ScratchRoot:  scratchRoot,
		RangeStart:   25000,
		Stride:       10,
		MaxSlots:     4,
		Getenv:       getenv,
		ProbePort:    func(int) error { return nil },
	})
	if err != nil {
		t.Fatalf("AcquirePortLease: %v", err)
	}
	scratchDir := ScratchDirForLease(lease, scratchRoot)
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("expected scratch dir %q to exist: %v", scratchDir, err)
	}

	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	remoteCalled := false
	res, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:       repoDir,
		CallerWorkdir: repoDir,
		Branch:        branch,
		DefaultBranch: "main",
		Owner:         "o",
		Repo:          "r",
		PRNumber:      212,
		Session:       "BS-test",
		LedgerDir:     ledgerDir,
		Getenv:        getenv,
		DeleteRemoteBranchFn: func(_ context.Context, owner, repo, b string) (gh.RemoteBranchDeleteResult, error) {
			remoteCalled = true
			return gh.RemoteBranchDeleteResult{Owner: owner, Repo: repo, Branch: b, Deleted: true}, nil
		},
	})
	if err != nil {
		t.Fatalf("CleanupMergedBranch error: %v", err)
	}
	if !remoteCalled || !res.RemoteDeleted || !res.WorktreeRemoved || !res.LocalBranchDeleted || res.Deferred {
		t.Fatalf("unexpected cleanup result: %+v (remoteCalled=%v)", res, remoteCalled)
	}

	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %q to be removed, stat err = %v", wtPath, err)
	}
	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Fatalf("expected scratch dir %q to be reaped, stat err = %v", scratchDir, err)
	}
	leases, err := ListPortLeases(PortLeaseOptions{StateDir: stateDir, Getenv: getenv})
	if err != nil {
		t.Fatalf("ListPortLeases: %v", err)
	}
	if len(leases) != 0 {
		t.Fatalf("expected 0 remaining port leases, got %d", len(leases))
	}

	exists, err := gitLocalBranchExists(context.Background(), repoDir, branch)
	if err != nil {
		t.Fatalf("gitLocalBranchExists: %v", err)
	}
	if exists {
		t.Fatalf("expected local branch %q to be deleted", branch)
	}

	evs := readLedgerEvents(t, ledgerDir)
	if len(evs) != 2 {
		t.Fatalf("expected 2 ledger events, got %d", len(evs))
	}
	if evs[0].Type != ledger.EventWorktreeCleaned || evs[1].Type != ledger.EventBranchDeleted {
		t.Fatalf("unexpected ledger event types: %s, %s", evs[0].Type, evs[1].Type)
	}
}

func TestCleanupMergedBranch_DirtyWorktreeDeferred(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fileName string
		content  string
		tracked  bool
	}{
		{name: "modified_tracked", fileName: "README.md", content: "uncommitted edit\n", tracked: true},
		{name: "untracked_file", fileName: "notes.tmp", content: "keep me\n", tracked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoDir := initCleanupTestGitRepo(t)
			wtPath := filepath.Join(t.TempDir(), "wt-dirty")
			branch := "feat/dirty-" + tc.name
			addSquashMergedWorktree(t, repoDir, branch, wtPath)

			dirtyPath := filepath.Join(wtPath, tc.fileName)
			if err := os.WriteFile(dirtyPath, []byte(tc.content), 0o644); err != nil {
				t.Fatalf("write dirty file: %v", err)
			}

			ledgerDir := filepath.Join(t.TempDir(), "ledger")
			res, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
				Workdir:       repoDir,
				CallerWorkdir: repoDir,
				Branch:        branch,
				DefaultBranch: "main",
				PRNumber:      101,
				LedgerDir:     ledgerDir,
				SkipRemote:    true,
			})
			if err != nil {
				t.Fatalf("expected nil error on dirty worktree defer, got: %v", err)
			}
			if !res.Deferred || res.DeferReason != CleanupDeferReasonDirtyWorktree || res.WorktreeRemoved || res.LocalBranchDeleted {
				t.Fatalf("unexpected result: %+v", res)
			}

			got, err := os.ReadFile(dirtyPath)
			if err != nil || string(got) != tc.content {
				t.Fatalf("uncommitted file was not preserved: err=%v got=%q", err, string(got))
			}

			evs := readLedgerEvents(t, ledgerDir)
			if len(evs) != 1 || evs[0].Type != ledger.EventCleanupDeferred {
				t.Fatalf("expected 1 CLEANUP_DEFERRED event, got %+v", evs)
			}
		})
	}
}

func TestCleanupMergedBranch_ActiveCallerAndPrimaryGuards(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	wtPath := filepath.Join(t.TempDir(), "wt-active")
	branch := "feat/active-wt"
	addSquashMergedWorktree(t, repoDir, branch, wtPath)

	subDir := filepath.Join(wtPath, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subDir: %v", err)
	}

	// Active caller inside worktree subdirectory must defer.
	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	res, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:       repoDir,
		CallerWorkdir: subDir,
		Branch:        branch,
		DefaultBranch: "main",
		LedgerDir:     ledgerDir,
		SkipRemote:    true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Deferred || res.DeferReason != CleanupDeferReasonActiveWorkdir || res.WorktreeRemoved {
		t.Fatalf("expected active_workdir defer, got %+v", res)
	}

	// Primary worktree holding a non-protected branch must never be removed.
	runGitTest(t, repoDir, "checkout", "-b", "feat/on-primary")
	resPrimary, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:       repoDir,
		CallerWorkdir: t.TempDir(),
		Branch:        "feat/on-primary",
		DefaultBranch: "main",
		LedgerDir:     ledgerDir,
		SkipRemote:    true,
	})
	if err != nil {
		t.Fatalf("unexpected error on primary guard: %v", err)
	}
	if !resPrimary.Deferred || resPrimary.DeferReason != CleanupDeferReasonPrimaryWorktree || resPrimary.WorktreeRemoved {
		t.Fatalf("expected primary_worktree defer, got %+v", resPrimary)
	}

	// Protected branches must be unconditionally rejected.
	for _, protected := range []string{"main", "master", "HEAD", "", "custom-base"} {
		if _, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
			Workdir:       repoDir,
			Branch:        protected,
			DefaultBranch: "custom-base",
			SkipRemote:    true,
		}); err == nil {
			t.Fatalf("expected protected branch %q to be rejected", protected)
		}
	}
}

func TestSweepDeferredCleanups(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	wtPath := filepath.Join(t.TempDir(), "wt-sweep")
	branch := "feat/sweep-me"
	addSquashMergedWorktree(t, repoDir, branch, wtPath)

	untracked := filepath.Join(wtPath, "wip.txt")
	if err := os.WriteFile(untracked, []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("write wip.txt: %v", err)
	}

	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	baseOpts := PostMergeCleanupOptions{
		Workdir:             repoDir,
		CallerWorkdir:       repoDir,
		Branch:              branch,
		DefaultBranch:       "main",
		PRNumber:            303,
		LedgerDir:           ledgerDir,
		SkipRemote:          true,
		ReapWorktreeLeaseFn: func(string) error { return nil },
		Now:                 func() time.Time { return time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) },
	}

	// Pass 1: dirty worktree -> deferred.
	res1, err := CleanupMergedBranch(context.Background(), baseOpts)
	if err != nil {
		t.Fatalf("pass 1 error: %v", err)
	}
	if !res1.Deferred {
		t.Fatalf("expected pass 1 to defer, got %+v", res1)
	}

	// Sweep while still dirty -> stays deferred without duplicating ledger events.
	sweep1, err := SweepDeferredCleanups(context.Background(), baseOpts)
	if err != nil {
		t.Fatalf("sweep 1 error: %v", err)
	}
	if sweep1.Checked != 1 || sweep1.Deferred != 1 || sweep1.Cleaned != 0 {
		t.Fatalf("unexpected sweep 1 summary: %+v", sweep1)
	}
	evs := readLedgerEvents(t, ledgerDir)
	if len(evs) != 1 {
		t.Fatalf("expected 1 ledger event (no duplicate defer), got %d", len(evs))
	}

	// Clean up the untracked file and run sweep pass 2 -> reaps worktree & branch.
	if err := os.Remove(untracked); err != nil {
		t.Fatalf("remove wip.txt: %v", err)
	}
	sweep2, err := SweepDeferredCleanups(context.Background(), baseOpts)
	if err != nil {
		t.Fatalf("sweep 2 error: %v", err)
	}
	if sweep2.Checked != 1 || sweep2.Cleaned != 1 || sweep2.Deferred != 0 {
		t.Fatalf("unexpected sweep 2 summary: %+v", sweep2)
	}

	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %q to be removed after sweep", wtPath)
	}
	exists, err := gitLocalBranchExists(context.Background(), repoDir, branch)
	if err != nil {
		t.Fatalf("gitLocalBranchExists: %v", err)
	}
	if exists {
		t.Fatalf("expected branch %q to be deleted after sweep", branch)
	}

	// Verify ledger now has CLEANUP_DEFERRED, WORKTREE_CLEANED, BRANCH_DELETED.
	evs = readLedgerEvents(t, ledgerDir)
	if len(evs) != 3 {
		t.Fatalf("expected 3 ledger events, got %d", len(evs))
	}
	var cleanedPayload CleanupLedgerPayload
	if err := json.Unmarshal(evs[1].Payload, &cleanedPayload); err != nil {
		t.Fatalf("unmarshal WORKTREE_CLEANED payload: %v", err)
	}
	if cleanedPayload.Branch != branch || cleanedPayload.PRNumber != 303 {
		t.Fatalf("unexpected WORKTREE_CLEANED payload: %+v", cleanedPayload)
	}

	// Pass 3 sweep should have 0 pending targets.
	sweep3, err := SweepDeferredCleanups(context.Background(), baseOpts)
	if err != nil {
		t.Fatalf("sweep 3 error: %v", err)
	}
	if sweep3.Checked != 0 {
		t.Fatalf("expected 0 pending targets on sweep 3, got %+v", sweep3)
	}
}

func TestWorktreeLease_IssueVerifyTamperExpiryRelease(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	wtPath := filepath.Join(t.TempDir(), "wt-leased")
	branch := "feat/leased"
	addSquashMergedWorktree(t, repoDir, branch, wtPath)

	keyPath := filepath.Join(t.TempDir(), "grant.key")
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	leaseOpts := WorktreeLeaseOptions{
		Workdir:      repoDir,
		GrantKeyPath: keyPath,
		Now:          func() time.Time { return now },
	}

	lease, err := IssueWorktreeLease(leaseOpts, WorktreeLeaseRequest{
		WorktreePath: wtPath,
		Holder:       "builder-1",
		Session:      "BS-test",
		Branch:       branch,
		TTL:          30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("IssueWorktreeLease: %v", err)
	}
	if err := VerifyWorktreeLease(leaseOpts, lease, now); err != nil {
		t.Fatalf("VerifyWorktreeLease valid: %v", err)
	}

	// Active listing should include the valid lease.
	active, err := ListActiveWorktreeLeases(leaseOpts, now)
	if err != nil {
		t.Fatalf("ListActiveWorktreeLeases: %v", err)
	}
	if len(active) != 1 || active[0].Holder != "builder-1" {
		t.Fatalf("unexpected active leases: %+v", active)
	}

	// Tampering must fail verification.
	tampered := lease
	tampered.Holder = "attacker"
	if err := VerifyWorktreeLease(leaseOpts, tampered, now); err == nil {
		t.Fatal("expected tampered lease to fail verification")
	}

	// Expiry must fail verification.
	if err := VerifyWorktreeLease(leaseOpts, lease, now.Add(31*time.Minute)); err == nil {
		t.Fatal("expected expired lease to fail verification")
	}

	// Clean worktree with valid unexpired lease MUST be deferred by CleanupMergedBranch.
	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	res, err := CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:             repoDir,
		CallerWorkdir:       repoDir,
		Branch:              branch,
		DefaultBranch:       "main",
		LedgerDir:           ledgerDir,
		GrantKeyPath:        keyPath,
		SkipRemote:          true,
		ReapWorktreeLeaseFn: func(string) error { return nil },
		Now:                 func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("CleanupMergedBranch with active lease: %v", err)
	}
	if !res.Deferred || res.DeferReason != CleanupDeferReasonActiveSignedLease || res.WorktreeRemoved {
		t.Fatalf("expected active_signed_lease defer, got %+v", res)
	}

	// Expired lease (advance clock past TTL) MUST NOT block cleanup!
	expiredNow := now.Add(31 * time.Minute)
	sweepRes, err := SweepDeferredCleanups(context.Background(), PostMergeCleanupOptions{
		Workdir:             repoDir,
		CallerWorkdir:       repoDir,
		DefaultBranch:       "main",
		LedgerDir:           ledgerDir,
		GrantKeyPath:        keyPath,
		SkipRemote:          true,
		ReapWorktreeLeaseFn: func(string) error { return nil },
		Now:                 func() time.Time { return expiredNow },
	})
	if err != nil {
		t.Fatalf("SweepDeferredCleanups after lease expiry: %v", err)
	}
	if sweepRes.Checked != 1 || sweepRes.Cleaned != 1 {
		t.Fatalf("expected expired lease worktree to be cleaned, got %+v", sweepRes)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %q to be removed after lease expiry", wtPath)
	}

	// ReleaseWorktreeLease should be idempotent even after removal.
	if err := ReleaseWorktreeLease(leaseOpts, wtPath); err != nil {
		t.Fatalf("ReleaseWorktreeLease: %v", err)
	}
}

func TestResolveCleanupThresholdAndEvaluateSweep(t *testing.T) {
	t.Parallel()
	if got := ResolveCleanupThreshold("", func(string) string { return "" }); got != DefaultCleanupThreshold {
		t.Fatalf("default threshold = %d, want %d", got, DefaultCleanupThreshold)
	}
	if got := ResolveCleanupThreshold("", func(k string) string {
		if k == EnvCleanupThreshold {
			return "5"
		}
		return ""
	}); got != 5 {
		t.Fatalf("env threshold = %d, want 5", got)
	}

	repoDir := initCleanupTestGitRepo(t)
	wtClean := filepath.Join(t.TempDir(), "wt-thresh-clean")
	wtLeased := filepath.Join(t.TempDir(), "wt-thresh-leased")
	addSquashMergedWorktree(t, repoDir, "feat/thresh-clean", wtClean)
	addSquashMergedWorktree(t, repoDir, "feat/thresh-leased", wtLeased)

	// Also add a fast-forward merged local-only branch.
	runGitTest(t, repoDir, "branch", "feat/merged-local", "main")

	keyPath := filepath.Join(t.TempDir(), "grant.key")
	now := time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	if _, err := IssueWorktreeLease(WorktreeLeaseOptions{
		Workdir:      repoDir,
		GrantKeyPath: keyPath,
		Now:          func() time.Time { return now },
	}, WorktreeLeaseRequest{
		WorktreePath: wtLeased,
		Holder:       "builder-2",
		Session:      "BS-test",
		Branch:       "feat/thresh-leased",
		TTL:          time.Hour,
	}); err != nil {
		t.Fatalf("IssueWorktreeLease: %v", err)
	}

	wts, branches, err := bsq.CountWorktreesAndBranches(repoDir)
	if err != nil {
		t.Fatalf("CountWorktreesAndBranches: %v", err)
	}
	if wts != 3 || branches != 4 {
		t.Fatalf("counts = (%d, %d), want (3, 4)", wts, branches)
	}

	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	// Defer feat/thresh-clean first so SweepDeferredCleanups picks up the squash-merged worktree.
	// Simulate by writing a CLEANUP_DEFERRED event or running CleanupMergedBranch while active.
	_, err = CleanupMergedBranch(context.Background(), PostMergeCleanupOptions{
		Workdir:       repoDir,
		CallerWorkdir: wtClean,
		Branch:        "feat/thresh-clean",
		DefaultBranch: "main",
		LedgerDir:     ledgerDir,
		GrantKeyPath:  keyPath,
		SkipRemote:    true,
	})
	if err != nil {
		t.Fatalf("seed defer: %v", err)
	}

	getenv := func(k string) string {
		if k == EnvCleanupThreshold {
			return "3"
		}
		return os.Getenv(k)
	}
	threshRes, err := EvaluateAndSweepThreshold(context.Background(), PostMergeCleanupOptions{
		Workdir:             repoDir,
		CallerWorkdir:       repoDir,
		DefaultBranch:       "main",
		LedgerDir:           ledgerDir,
		GrantKeyPath:        keyPath,
		Getenv:              getenv,
		SkipRemote:          true,
		ReapWorktreeLeaseFn: func(string) error { return nil },
		Now:                 func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("EvaluateAndSweepThreshold: %v", err)
	}
	if !threshRes.Exceeded || threshRes.Threshold != 3 {
		t.Fatalf("expected threshold exceeded, got %+v", threshRes)
	}
	if threshRes.Sweep.Cleaned != 1 {
		t.Fatalf("expected 1 deferred squash-merged worktree cleaned, got %+v", threshRes.Sweep)
	}

	// Leased worktree must still exist!
	if _, err := os.Stat(wtLeased); err != nil {
		t.Fatalf("expected leased worktree %q to remain untouched: %v", wtLeased, err)
	}
	// Clean unleased worktree must be removed!
	if _, err := os.Stat(wtClean); !os.IsNotExist(err) {
		t.Fatalf("expected clean worktree %q to be removed", wtClean)
	}
	// Local-only git-merged branch must be deleted!
	if exists, err := gitLocalBranchExists(context.Background(), repoDir, "feat/merged-local"); err != nil || exists {
		t.Fatalf("expected feat/merged-local to be deleted (exists=%v, err=%v)", exists, err)
	}

	// Verify CLEANUP_THRESHOLD_EXCEEDED event was emitted.
	evs := readLedgerEvents(t, ledgerDir)
	foundThreshold := false
	for _, ev := range evs {
		if ev.Type == ledger.EventCleanupThresholdExceeded {
			foundThreshold = true
			break
		}
	}
	if !foundThreshold {
		t.Fatalf("expected %s event in ledger, got %+v", ledger.EventCleanupThresholdExceeded, evs)
	}
}
