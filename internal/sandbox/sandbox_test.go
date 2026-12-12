package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func TestCompileFromGrantDefaultsAndProtectedPaths(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	wt := filepath.Join(tmp, "wt")
	now := time.Now().UTC()

	g := policy.WorktreeGrant{
		Version:      policy.WorktreeGrantVersion,
		RunID:        "run-1",
		Session:      "sess-1",
		Role:         policy.RoleBuilder,
		TaskID:       "task-1",
		AgentID:      "builder-1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}

	prof, err := CompileFromGrant(g, CompileOptions{
		HomeDir: home,
		Getenv:  func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("CompileFromGrant: %v", err)
	}
	if prof.NetworkPolicy != policy.NetworkPolicyLoopback {
		t.Fatalf("NetworkPolicy = %q, want %q", prof.NetworkPolicy, policy.NetworkPolicyLoopback)
	}
	if prof.SyscallProfile != policy.SyscallProfileBuilder {
		t.Fatalf("SyscallProfile = %q, want %q", prof.SyscallProfile, policy.SyscallProfileBuilder)
	}
	for _, wantRel := range []string{".git/config", ".git/hooks", ".gemini", ".claude", ".bsq/worktree-grant.json"} {
		want := filepath.Join(prof.WorktreeRoot, wantRel)
		if !slices.Contains(prof.ProtectedWritePaths, want) {
			t.Errorf("missing protected write path %q in %v", want, prof.ProtectedWritePaths)
		}
	}
	if !slices.Contains(prof.DeniedReadPaths, filepath.Join(home, ".ssh")) {
		t.Errorf("missing ~/.ssh in DeniedReadPaths: %v", prof.DeniedReadPaths)
	}
	if !slices.Contains(prof.DeniedReadPaths, filepath.Join(home, ".aws")) {
		t.Errorf("missing ~/.aws in DeniedReadPaths: %v", prof.DeniedReadPaths)
	}
}

func TestCapabilities(t *testing.T) {
	t.Parallel()
	caps := Capabilities()
	if caps.OS == "" || caps.Arch == "" || caps.Backend == "" {
		t.Fatalf("expected non-empty OS/Arch/Backend in Capabilities(), got %+v", caps)
	}
	if strings.TrimSpace(caps.Detail) == "" {
		t.Fatalf("expected non-empty Detail in Capabilities(), got %+v", caps)
	}
}
