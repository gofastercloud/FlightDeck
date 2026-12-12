//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func TestLinuxSandboxSubprocessHelper(t *testing.T) {
	wt := os.Getenv("BSQ_TEST_SANDBOX_WT")
	if wt == "" {
		return
	}
	secret := os.Getenv("BSQ_TEST_SANDBOX_SECRET")
	outside := os.Getenv("BSQ_TEST_SANDBOX_OUTSIDE")

	now := time.Now().UTC()
	prof, err := CompileFromGrant(policy.NormaliseGrantV2Defaults(policy.WorktreeGrant{
		Version:        policy.WorktreeGrantVersion2,
		RunID:          "run-linux-1",
		Session:        "sess-linux-1",
		Role:           policy.RoleBuilder,
		TaskID:         "task-330",
		AgentID:        "builder-linux",
		WorktreeRoot:   wt,
		AllowedGlobs:   []string{"**"},
		NetworkPolicy:  policy.NetworkPolicyNone,
		SyscallProfile: policy.SyscallProfileStrict,
		IssuedAt:       now.Format(time.RFC3339),
		ExpiresAt:      now.Add(time.Hour).Format(time.RFC3339),
	}), CompileOptions{Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatalf("CompileFromGrant: %v", err)
	}
	if err := ApplyCurrentProcess(prof); err != nil {
		t.Fatalf("ApplyCurrentProcess: %v", err)
	}

	if err := os.WriteFile(filepath.Join(wt, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("expected write inside worktree to succeed: %v", err)
	}
	if _, err := os.ReadFile(secret); err == nil {
		t.Fatalf("expected read of secret %q to fail under Landlock", secret)
	}
	if err := os.WriteFile(outside, []byte("escape"), 0o644); err == nil {
		t.Fatalf("expected write outside worktree %q to fail under Landlock", outside)
	}
}

func TestLinuxSandboxEnforcement(t *testing.T) {
	caps := Capabilities()
	if !caps.LandlockAvailable || !caps.SeccompAvailable {
		t.Skipf("Linux Landlock/seccomp unavailable in this environment (#330): %s", caps.Detail)
	}
	tmp := t.TempDir()
	wt := filepath.Join(tmp, "wt")
	secret := filepath.Join(tmp, "home", ".ssh", "id_rsa")
	outside := filepath.Join(tmp, "outside.txt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(secret), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestLinuxSandboxSubprocessHelper$")
	cmd.Env = append(os.Environ(),
		"BSQ_TEST_SANDBOX_WT="+wt,
		"BSQ_TEST_SANDBOX_SECRET="+secret,
		"BSQ_TEST_SANDBOX_OUTSIDE="+outside,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Linux sandbox subprocess failed: %v\n%s", err, string(out))
	}
}

func TestLandlockHandledNetFlags(t *testing.T) {
	t.Parallel()
	if got := landlockHandledNet(3, policy.NetworkPolicyNone); got != 0 {
		t.Fatalf("ABI 3 must return 0 handledNet, got %#x", got)
	}
	if got := landlockHandledNet(4, policy.NetworkPolicyLoopback); got != 0 {
		t.Fatalf("loopback must return 0 handledNet on ABI v4+, got %#x", got)
	}
	if got := landlockHandledNet(4, ""); got != 0 {
		t.Fatalf("empty network_policy must return 0 handledNet on ABI v4+, got %#x", got)
	}
	wantNone := uint64(landlockAccessNetBindTCP | landlockAccessNetConnectTCP)
	if got := landlockHandledNet(4, policy.NetworkPolicyNone); got != wantNone {
		t.Fatalf("none handledNet = %#x, want %#x", got, wantNone)
	}
	if got := landlockHandledNet(4, policy.NetworkPolicyAllowlist); got != landlockAccessNetConnectTCP {
		t.Fatalf("allowlist handledNet = %#x, want %#x", got, uint64(landlockAccessNetConnectTCP))
	}
}
