package policy

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorktreeGrantV2SignVerifyAndV1BackwardsCompat(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	wt, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now().UTC()

	// 1. V1 grant JSON must remain 100% free of v2 keys.
	v1 := WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "run-v1",
		Session:      "sess-1",
		Role:         RoleBuilder,
		TaskID:       "task-v1",
		AgentID:      "builder-1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}
	signedV1, err := SignWorktreeGrant(v1, key)
	if err != nil {
		t.Fatalf("SignWorktreeGrant(v1): %v", err)
	}
	rawV1, err := json.Marshal(signedV1)
	if err != nil {
		t.Fatal(err)
	}
	for _, v2Key := range []string{`"sub"`, `"act"`, `"aud"`, `"allowed_tools"`, `"allowed_binaries"`, `"network_policy"`, `"syscall_profile"`} {
		if strings.Contains(string(rawV1), v2Key) {
			t.Fatalf("v1 grant JSON leaked v2 key %s: %s", v2Key, string(rawV1))
		}
	}
	if err := VerifyWorktreeGrant(signedV1, wt, key, now); err != nil {
		t.Fatalf("VerifyWorktreeGrant(v1): %v", err)
	}

	// 2. V2 grant with RFC 8707/9396/8693 claims signs and verifies cleanly.
	v2 := NormaliseGrantV2Defaults(WorktreeGrant{
		Version:         WorktreeGrantVersion2,
		RunID:           "run-v2",
		Session:         "sess-2",
		Role:            RoleBuilder,
		TaskID:          "task-330",
		AgentID:         "builder-330",
		WorktreeRoot:    wt,
		AllowedGlobs:    []string{"internal/**"},
		Sub:             "human:alice@example.com",
		Act:             NewActorChain(ActorClaim{Sub: "agent:builder-330", Role: RoleBuilder}, ActorClaim{Sub: "agent:cto-1", Role: RoleCTO}),
		Aud:             []string{"bsq://worktree/330"},
		AllowedTools:    []string{"edit_file", "run_command", "read_file"},
		AllowedMCPTools: []string{"mcp__github__get_*"},
		AllowedBinaries: []string{"go", "git"},
		NetworkPolicy:   NetworkPolicyAllowlist,
		EgressAllowlist: []string{"127.0.0.1:8080"},
		SyscallProfile:  SyscallProfileStrict,
		IssuedAt:        now.Format(time.RFC3339),
		ExpiresAt:       now.Add(time.Hour).Format(time.RFC3339),
	})
	signedV2, err := SignWorktreeGrant(v2, key)
	if err != nil {
		t.Fatalf("SignWorktreeGrant(v2): %v", err)
	}
	if err := VerifyWorktreeGrant(signedV2, wt, key, now); err != nil {
		t.Fatalf("VerifyWorktreeGrant(v2): %v", err)
	}
	if signedV2.Act == nil || signedV2.Act.Act == nil || signedV2.Act.Act.Sub != "agent:cto-1" {
		t.Fatalf("unexpected v2 actor chain: %+v", signedV2.Act)
	}

	// 3. Invalid v2 fields fail validation.
	badNet := v2
	badNet.NetworkPolicy = "open-internet"
	if _, err := SignWorktreeGrant(badNet, key); err == nil {
		t.Fatal("expected invalid network_policy to fail")
	}
	badAllowlist := v2
	badAllowlist.NetworkPolicy = NetworkPolicyAllowlist
	badAllowlist.EgressAllowlist = nil
	if _, err := SignWorktreeGrant(badAllowlist, key); err == nil {
		t.Fatal("expected allowlist without egress_allowlist to fail")
	}
	badSyscall := v2
	badSyscall.SyscallProfile = "unrestricted"
	if _, err := SignWorktreeGrant(badSyscall, key); err == nil {
		t.Fatal("expected invalid syscall_profile to fail")
	}
}

func TestEvaluatePolicyV2ToolMCPBinaryAllowlistsAndRequireBuilderGrant(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	wt, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now().UTC()

	grant, err := SignWorktreeGrant(NormaliseGrantV2Defaults(WorktreeGrant{
		Version:         WorktreeGrantVersion2,
		RunID:           "run-enforce",
		Session:         "sess-enforce",
		Role:            RoleBuilder,
		TaskID:          "task-330",
		AgentID:         "builder-enforce",
		WorktreeRoot:    wt,
		AllowedGlobs:    []string{"src/**"},
		AllowedTools:    []string{"edit_file", "run_command", "read_file"},
		AllowedMCPTools: []string{"mcp__github__get_*"},
		AllowedBinaries: []string{"go", "git"},
		IssuedAt:        now.Format(time.RFC3339),
		ExpiresAt:       now.Add(time.Hour).Format(time.RFC3339),
	}), key)
	if err != nil {
		t.Fatal(err)
	}

	// Allowed tool + allowed file.
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "edit_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "a.go")},
	}); !dec.Allowed {
		t.Fatalf("expected allowed edit_file, got deny: %s", dec.Reason)
	}

	// Disallowed non-MCP tool.
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "write_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "a.go")},
	}); dec.Allowed {
		t.Fatal("expected write_file to be denied by allowed_tools")
	}

	// Allowed MCP tool vs disallowed MCP tool.
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "mcp__github__get_issue",
	}); !dec.Allowed {
		t.Fatalf("expected mcp__github__get_issue to be allowed, got: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "mcp__slack__post_message",
	}); dec.Allowed {
		t.Fatal("expected mcp__slack__post_message to be denied by allowed_mcp_tools")
	}

	// Allowed binary vs disallowed binary (including subshell via shell_lex.go).
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "run_command", Args: map[string]any{"CommandLine": "go test ./..."},
	}); !dec.Allowed {
		t.Fatalf("expected go test to be allowed, got: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role: RoleBuilder, Grant: &grant, Cwd: wt,
		ToolName: "run_command", Args: map[string]any{"CommandLine": "go test ./... && curl https://example.com"},
	}); dec.Allowed {
		t.Fatal("expected chained curl to be denied by allowed_binaries")
	}

	// BSQ_REQUIRE_BUILDER_GRANT=1 fail-closed enforcement:
	// Without a grant, ResolveEffectiveRole maps empty BSQ_ROLE to RoleBuilder,
	// rejecting mutations while allowing non-credential reads.
	envReq := func(k string) string {
		if k == "BSQ_REQUIRE_BUILDER_GRANT" {
			return "1"
		}
		return ""
	}
	res := ResolveEffectiveRole(wt, nil, envReq, key, now)
	if res.Role != RoleBuilder || res.Grant != nil {
		t.Fatalf("expected RoleBuilder with nil grant under BSQ_REQUIRE_BUILDER_GRANT=1, got %+v", res)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role: res.Role, Grant: res.Grant, Cwd: wt,
		ToolName: "edit_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "a.go")},
	}); dec.Allowed {
		t.Fatal("expected ungranted builder edit_file to be denied under BSQ_REQUIRE_BUILDER_GRANT=1")
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role: res.Role, Grant: res.Grant, Cwd: wt,
		ToolName: "read_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "a.go")},
	}); !dec.Allowed {
		t.Fatalf("expected non-credential read_file to be allowed, got: %s", dec.Reason)
	}

	// Once a valid signed grant is written, ResolveEffectiveRole accepts it.
	if _, err := WriteWorktreeGrant(wt, grant, key); err != nil {
		t.Fatalf("WriteWorktreeGrant: %v", err)
	}
	resGranted := ResolveEffectiveRole(wt, nil, envReq, key, now)
	if resGranted.FailClosed || resGranted.Grant == nil || resGranted.Role != RoleBuilder {
		t.Fatalf("expected valid signed grant to be accepted, got %+v", resGranted)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role: resGranted.Role, Grant: resGranted.Grant, Cwd: wt,
		ToolName: "edit_file", Args: map[string]any{"Path": filepath.Join(wt, "src", "a.go")},
	}); !dec.Allowed {
		t.Fatalf("expected granted builder edit_file to be allowed, got: %s", dec.Reason)
	}
}
