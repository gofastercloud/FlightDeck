package flightdeck

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPortLeaseAcquireAndRelease(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "state")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	wt1 := t.TempDir()
	wt2 := t.TempDir()

	baseTime := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	opts := PortLeaseOptions{
		Session:      "FD/Flight Deck",
		WorktreePath: wt1,
		PID:          101,
		PGID:         101,
		StateDir:     stateDir,
		ScratchRoot:  scratchRoot,
		RangeStart:   21000,
		Stride:       10,
		MaxSlots:     10,
		Now:          func() time.Time { return baseTime },
		PGIDAlive:    func(int) bool { return true },
		ProbePort:    func(int) error { return nil },
	}

	l0, err := AcquirePortLease(opts)
	if err != nil {
		t.Fatalf("AcquirePortLease(0) error = %v", err)
	}
	if l0.Slot != 0 || l0.BasePort != 21000 || l0.Stride != 10 {
		t.Fatalf("unexpected lease 0: %+v", l0)
	}

	leasesInfo, err := os.Stat(filepath.Join(stateDir, portLeasesFileName))
	if err != nil {
		t.Fatalf("stat port-leases.json: %v", err)
	}
	if perm := leasesInfo.Mode().Perm(); perm != 0600 {
		t.Fatalf("port-leases.json perm = %o, want 0600", perm)
	}

	scratchDir := ScratchDirForLease(l0, scratchRoot)
	scratchInfo, err := os.Stat(scratchDir)
	if err != nil {
		t.Fatalf("stat scratch dir: %v", err)
	}
	if perm := scratchInfo.Mode().Perm(); perm != 0700 {
		t.Fatalf("scratch dir perm = %o, want 0700", perm)
	}

	opts2 := opts
	opts2.WorktreePath = wt2
	opts2.PID = 102
	opts2.PGID = 102
	l1, err := AcquirePortLease(opts2)
	if err != nil {
		t.Fatalf("AcquirePortLease(1) error = %v", err)
	}
	if l1.Slot != 1 || l1.BasePort != 21010 {
		t.Fatalf("unexpected lease 1: %+v", l1)
	}

	if err := ReleasePortLease(opts, 0); err != nil {
		t.Fatalf("ReleasePortLease(0) error = %v", err)
	}

	lReused, err := AcquirePortLease(opts)
	if err != nil {
		t.Fatalf("AcquirePortLease(reused) error = %v", err)
	}
	if lReused.Slot != 0 {
		t.Fatalf("expected reused slot 0, got %d", lReused.Slot)
	}

	if err := ReleasePortLeaseByWorktree(opts, wt2); err != nil {
		t.Fatalf("ReleasePortLeaseByWorktree(wt2) error = %v", err)
	}
	remaining, err := ListPortLeases(opts)
	if err != nil {
		t.Fatalf("ListPortLeases error = %v", err)
	}
	if len(remaining) != 1 || remaining[0].Slot != 0 {
		t.Fatalf("unexpected remaining leases: %+v", remaining)
	}
}

func TestPortLeasePrunesStalePGIDAndMissingWorktree(t *testing.T) {
	t.Parallel()

	stateDir := filepath.Join(t.TempDir(), "state")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	liveWT := t.TempDir()
	missingWT := filepath.Join(t.TempDir(), "does-not-exist")
	newWT := t.TempDir()

	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	seed := []PortLease{
		{Slot: 0, BasePort: 22000, Stride: 10, Session: "s", WorktreePath: liveWT, PGID: 5000},
		{Slot: 1, BasePort: 22010, Stride: 10, Session: "s", WorktreePath: missingWT, PGID: 5001},
		{Slot: 2, BasePort: 22020, Stride: 10, Session: "s", WorktreePath: liveWT, PGID: 5002},
	}
	if err := writePortLeasesFileAtomic(filepath.Join(stateDir, portLeasesFileName), seed); err != nil {
		t.Fatal(err)
	}

	opts := PortLeaseOptions{
		Session:      "s",
		WorktreePath: newWT,
		PID:          6000,
		PGID:         6000,
		StateDir:     stateDir,
		ScratchRoot:  scratchRoot,
		RangeStart:   22000,
		Stride:       10,
		MaxSlots:     10,
		PGIDAlive: func(pgid int) bool {
			return pgid != 5000
		},
		ProbePort: func(int) error { return nil },
	}

	acquired, err := AcquirePortLease(opts)
	if err != nil {
		t.Fatalf("AcquirePortLease error = %v", err)
	}
	if acquired.Slot != 0 {
		t.Fatalf("expected pruned slot 0 to be reallocated, got %d", acquired.Slot)
	}

	leases, err := ListPortLeases(opts)
	if err != nil {
		t.Fatalf("ListPortLeases error = %v", err)
	}
	if len(leases) != 2 || leases[0].Slot != 0 || leases[1].Slot != 2 {
		t.Fatalf("unexpected active leases after prune: %+v", leases)
	}
}

func TestPortLeaseLiveProbeSkipsBusyBlock(t *testing.T) {
	t.Parallel()

	// Bind a real loopback port and verify real net.Listen probing skips its block.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen error = %v", err)
	}
	defer ln.Close()
	busyPort := ln.Addr().(*net.TCPAddr).Port

	stateDir := filepath.Join(t.TempDir(), "state")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	wt := t.TempDir()

	// Place busyPort inside slot 0 (e.g. RangeStart = busyPort - 2, Stride = 5).
	opts := PortLeaseOptions{
		Session:      "probe",
		WorktreePath: wt,
		PID:          111,
		PGID:         111,
		StateDir:     stateDir,
		ScratchRoot:  scratchRoot,
		RangeStart:   busyPort - 2,
		Stride:       5,
		MaxSlots:     10,
		PGIDAlive:    func(int) bool { return true },
	}

	// If slot 1 happens to collide with an unrelated ephemeral port on the host,
	// we still verify slot 0 was skipped.
	lease, err := AcquirePortLease(opts)
	if err != nil {
		t.Fatalf("AcquirePortLease error = %v", err)
	}
	if lease.Slot == 0 {
		t.Fatalf("expected slot 0 containing busy port %d to be skipped", busyPort)
	}

	// Deterministic ProbePort test: fail mid-stride port on slot 0.
	optsDet := PortLeaseOptions{
		Session:      "probe-det",
		WorktreePath: wt,
		PID:          112,
		PGID:         112,
		StateDir:     filepath.Join(t.TempDir(), "state2"),
		ScratchRoot:  scratchRoot,
		RangeStart:   23000,
		Stride:       10,
		MaxSlots:     5,
		PGIDAlive:    func(int) bool { return true },
		ProbePort: func(p int) error {
			if p == 23005 {
				return errors.New("address already in use")
			}
			return nil
		},
	}
	detLease, err := AcquirePortLease(optsDet)
	if err != nil {
		t.Fatalf("AcquirePortLease deterministic error = %v", err)
	}
	if detLease.Slot != 1 || detLease.BasePort != 23010 {
		t.Fatalf("expected slot 1 (base 23010), got %+v", detLease)
	}
}

func TestPortLeaseRejectsProtectedPGID(t *testing.T) {
	t.Parallel()

	_, err := AcquirePortLease(PortLeaseOptions{
		Session:        "s",
		WorktreePath:   t.TempDir(),
		PGID:           4242,
		ProtectedPGIDs: []int{1111, 4242},
		StateDir:       t.TempDir(),
		ScratchRoot:    t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "protected pgid") {
		t.Fatalf("expected protected pgid error, got %v", err)
	}
}

func TestPortLeaseHeartbeatAndEnvFormatting(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	opts := PortLeaseOptions{
		Session:      "hb",
		WorktreePath: t.TempDir(),
		PID:          200,
		PGID:         200,
		StateDir:     t.TempDir(),
		ScratchRoot:  t.TempDir(),
		RangeStart:   24000,
		Stride:       10,
		MaxSlots:     5,
		Now:          func() time.Time { return now },
		PGIDAlive:    func(int) bool { return true },
		ProbePort:    func(int) error { return nil },
	}
	lease, err := AcquirePortLease(opts)
	if err != nil {
		t.Fatal(err)
	}

	later := now.Add(30 * time.Second)
	opts.Now = func() time.Time { return later }
	if err := HeartbeatPortLease(opts, lease.Slot); err != nil {
		t.Fatalf("HeartbeatPortLease error = %v", err)
	}
	leases, err := ListPortLeases(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(leases) != 1 || !leases[0].HeartbeatAt.Equal(later) {
		t.Fatalf("expected HeartbeatAt=%v, got %+v", later, leases)
	}

	envMap := PortLeaseEnvMap(lease, opts.ScratchRoot)
	wantKeys := map[string]string{
		"FLIGHTDECK_WORKTREE_SLOT": "0",
		"FLIGHTDECK_PORT_BASE":     "24000",
		"FLIGHTDECK_PORT_HTTP":     "24000",
		"FLIGHTDECK_PORT_MCP":      "24001",
		"FLIGHTDECK_PORT_METRICS":  "24002",
		"FLIGHTDECK_SCRATCH_DIR":   ScratchDirForLease(lease, opts.ScratchRoot),
	}
	for k, want := range wantKeys {
		if got := envMap[k]; got != want {
			t.Errorf("envMap[%q] = %q, want %q", k, got, want)
		}
	}

	exports := FormatClaudeEnvExports(map[string]string{
		"FLIGHTDECK_PORT_BASE": "24000",
		"QUOTED_VAL":           "a'b",
	})
	wantExports := "export FLIGHTDECK_PORT_BASE='24000'\nexport QUOTED_VAL='a'\\''b'\n"
	if exports != wantExports {
		t.Fatalf("FormatClaudeEnvExports = %q, want %q", exports, wantExports)
	}
}

func TestWriteWorktreeEnvFileAndGitWorktreeExclude(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	repoDir := t.TempDir()
	runGit := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit(repoDir, "init")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "init")

	wtDir := filepath.Join(t.TempDir(), "wt-1")
	runGit(repoDir, "worktree", "add", "-b", "wt-branch", wtDir)

	envMap := map[string]string{
		"FLIGHTDECK_WORKTREE_SLOT": "3",
		"FLIGHTDECK_PORT_BASE":     "20030",
	}
	envPath, err := WriteWorktreeEnvFile(wtDir, envMap)
	if err != nil {
		t.Fatalf("WriteWorktreeEnvFile error = %v", err)
	}
	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatalf("stat %s: %v", envPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0640 {
		t.Fatalf(".env.flightdeck perm = %o, want 0640", perm)
	}

	// Second call must be idempotent for info/exclude.
	if _, err := WriteWorktreeEnvFile(wtDir, envMap); err != nil {
		t.Fatalf("second WriteWorktreeEnvFile error = %v", err)
	}

	status := runGit(wtDir, "status", "--porcelain")
	if status != "" {
		t.Fatalf("expected clean git status in worktree, got %q", status)
	}

	excludeRel := runGit(wtDir, "rev-parse", "--git-path", "info/exclude")
	excludePath := excludeRel
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(wtDir, excludePath)
	}
	excludeData, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("read exclude file %q: %v", excludePath, err)
	}
	if count := strings.Count(string(excludeData), fmt.Sprintf("%s\n", envFlightdeckFile)); count != 1 {
		t.Fatalf("expected exactly 1 %s entry in %q, got %d:\n%s", envFlightdeckFile, excludePath, count, excludeData)
	}
}
