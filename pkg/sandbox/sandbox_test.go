package sandbox_test

import (
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/pkg/grant"
	"github.com/gofastercloud/bordersquirrel/pkg/sandbox"
)

func TestSandboxFacadeCompileAndCapabilities(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	now := time.Now().UTC()
	g := grant.NormaliseV2Defaults(grant.WorktreeGrant{
		Version:      grant.Version2,
		RunID:        "run-s",
		Session:      "sess-s",
		Role:         grant.RoleBuilder,
		TaskID:       "task-s",
		AgentID:      "builder-s",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	})
	prof, err := sandbox.CompileFromGrant(g, sandbox.CompileOptions{
		HomeDir: t.TempDir(),
		Getenv:  func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("CompileFromGrant: %v", err)
	}
	if prof.WorktreeRoot == "" {
		t.Fatal("expected non-empty WorktreeRoot")
	}
	caps := sandbox.Capabilities()
	if caps.OS == "" || caps.Backend == "" {
		t.Fatalf("unexpected Capabilities: %+v", caps)
	}
}
