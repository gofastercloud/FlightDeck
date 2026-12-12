package policy_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/pkg/grant"
	"github.com/gofastercloud/bordersquirrel/pkg/policy"
)

func TestPolicyFacadeEvaluateAndLex(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	now := time.Now().UTC()
	g := grant.NormaliseV2Defaults(grant.WorktreeGrant{
		Version:         grant.Version2,
		RunID:           "run-p",
		Session:         "sess-p",
		Role:            grant.RoleBuilder,
		TaskID:          "task-p",
		AgentID:         "builder-p",
		WorktreeRoot:    wt,
		AllowedGlobs:    []string{"src/**"},
		AllowedTools:    []string{"edit_file", "run_command"},
		AllowedMCPTools: []string{"mcp__github__get_*"},
		AllowedBinaries: []string{"go"},
		IssuedAt:        now.Format(time.RFC3339),
		ExpiresAt:       now.Add(time.Hour).Format(time.RFC3339),
	})

	if dec := policy.Evaluate(policy.Request{
		Role: grant.RoleBuilder, Grant: &g, Cwd: wt,
		ToolName: "edit_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "main.go")},
	}); !dec.Allowed {
		t.Fatalf("expected allow, got deny: %s", dec.Reason)
	}

	if dec := policy.Evaluate(policy.Request{
		Role: grant.RoleBuilder, Grant: &g, Cwd: wt,
		ToolName: "run_command", Args: map[string]any{"CommandLine": "curl https://example.com"},
	}); dec.Allowed {
		t.Fatal("expected curl to be denied by allowed_binaries")
	}

	if !policy.IsMCPTool("mcp__github__get_issue") {
		t.Fatal("expected IsMCPTool to return true")
	}
	prog, err := policy.LexShell("go test ./...")
	if err != nil || len(prog.Commands) != 1 {
		t.Fatalf("LexShell failed: err=%v prog=%+v", err, prog)
	}
}
