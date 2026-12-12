package hook

import (
	"bytes"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/semver"
)

func testEnvLookup(m map[string]string) func(string) string {
	return func(k string) string {
		if m == nil {
			return ""
		}
		return m[k]
	}
}

func setupSignedGrantWorktree(t *testing.T, role string, allowed, denied []string) (wtRoot string, keyPath string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	tmp := t.TempDir()
	wtRoot = filepath.Join(tmp, "wt")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wtRoot, "init").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, string(out))
	}
	canonicalWt, err := filepath.EvalSymlinks(wtRoot)
	if err != nil {
		t.Fatal(err)
	}
	keyPath = filepath.Join(tmp, "grant.key")
	key := []byte("0123456789abcdef0123456789abcdef")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	grant := policy.WorktreeGrant{
		Version:      policy.WorktreeGrantVersion,
		RunID:        "run-42",
		Session:      "FD-Test",
		Role:         role,
		TaskID:       "task-1",
		AgentID:      "builder-1",
		CriticID:     "critic-1",
		WorktreeRoot: canonicalWt,
		AllowedGlobs: allowed,
		DeniedGlobs:  denied,
		IssuedAt:     now.Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Hour).Format(time.RFC3339),
	}
	if _, err := policy.WriteWorktreeGrant(canonicalWt, grant, key); err != nil {
		t.Fatalf("WriteWorktreeGrant: %v", err)
	}
	return canonicalWt, keyPath
}

func TestPreToolUseDualAdapter_AgyAndClaude(t *testing.T) {
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"internal/**"}, nil)
	env := testEnvLookup(map[string]string{
		bsq.EnvGrantKeyPath: keyPath,
	})

	// 1. Agy allow -> "{}\n"
	var out bytes.Buffer
	agyAllow := `{"cwd":` + `"` + wt + `"` + `,"toolCall":{"name":"edit_file","args":{"Path":"internal/app.go"}}}`
	RunHook("pre-tool-use", strings.NewReader(agyAllow), &out, "/dev/null", env)
	if out.String() != "{}\n" {
		t.Fatalf("agy allow = %q, want \"{}\\\\n\"", out.String())
	}

	// 2. Agy deny (outside AllowedGlobs) -> {"decision":"deny","reason":"[bsq] ..."}
	out.Reset()
	agyDeny := `{"cwd":` + `"` + wt + `"` + `,"toolCall":{"name":"edit_file","args":{"Path":"cmd/main.go"}}}`
	RunHook("guard", strings.NewReader(agyDeny), &out, "/dev/null", env)
	var agyResp map[string]string
	if err := json.Unmarshal(out.Bytes(), &agyResp); err != nil {
		t.Fatalf("unmarshal agy deny %q: %v", out.String(), err)
	}
	if agyResp["decision"] != "deny" || !strings.HasPrefix(agyResp["reason"], "[bsq]") {
		t.Fatalf("unexpected agy deny response: %+v", agyResp)
	}

	// 3. Claude allow -> EMPTY stdout ("")
	out.Reset()
	claudeAllow := `{"session_id":"s1","hook_event_name":"PreToolUse","cwd":` + `"` + wt + `"` + `,"tool_name":"Edit","tool_input":{"file_path":"internal/app.go"}}`
	RunHook("pre-tool-use", strings.NewReader(claudeAllow), &out, "/dev/null", env)
	if out.String() != "" {
		t.Fatalf("claude allow = %q, want empty stdout", out.String())
	}

	// 4. Claude deny -> hookSpecificOutput.permissionDecision == "deny"
	out.Reset()
	claudeDeny := `{"session_id":"s1","hook_event_name":"PreToolUse","cwd":` + `"` + wt + `"` + `,"tool_name":"Write","tool_input":{"file_path":".github/workflows/ci.yml"}}`
	RunHook("pre-tool-use", strings.NewReader(claudeDeny), &out, "/dev/null", env)
	var claudeResp struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &claudeResp); err != nil {
		t.Fatalf("unmarshal claude deny %q: %v", out.String(), err)
	}
	if claudeResp.HookSpecificOutput.HookEventName != "PreToolUse" ||
		claudeResp.HookSpecificOutput.PermissionDecision != "deny" ||
		!strings.HasPrefix(claudeResp.HookSpecificOutput.PermissionDecisionReason, "[bsq]") {
		t.Fatalf("unexpected claude deny response: %+v", claudeResp)
	}

	// 5. CoS (BSQ_ROLE=orchestrator) in a non-grant repo is denied on Edit, allowed on Read.
	cosRepo := t.TempDir()
	cosEnv := testEnvLookup(map[string]string{
		"BSQ_ROLE":    "orchestrator",
		"BSQ_BACKEND": "claude",
	})
	out.Reset()
	RunHook("pre-tool-use", strings.NewReader(`{"cwd":"`+cosRepo+`","tool_name":"Edit","tool_input":{"file_path":"internal/app.go"}}`), &out, "/dev/null", cosEnv)
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("expected CoS Edit to be denied, got %q", out.String())
	}
	out.Reset()
	RunHook("pre-tool-use", strings.NewReader(`{"cwd":"`+cosRepo+`","tool_name":"Read","tool_input":{"file_path":"internal/app.go"}}`), &out, "/dev/null", cosEnv)
	if out.String() != "" {
		t.Fatalf("expected CoS Read to be allowed with empty stdout, got %q", out.String())
	}

	// 6. Strict policy disabled -> allows.
	out.Reset()
	nonStrictEnv := testEnvLookup(map[string]string{
		"BSQ_ROLE":          "orchestrator",
		bsq.EnvStrictPolicy: "false",
	})
	RunHook("pre-tool-use", strings.NewReader(`{"cwd":"`+cosRepo+`","toolCall":{"name":"edit_file","args":{"Path":"internal/app.go"}}}`), &out, "/dev/null", nonStrictEnv)
	if out.String() != "{}\n" {
		t.Fatalf("expected non-strict agy allow, got %q", out.String())
	}
}

func TestPreToolUse_TamperedGrantFailsClosedAndLatencyBudget(t *testing.T) {
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"**"}, nil)
	// Tamper with the grant file.
	grantFile := filepath.Join(wt, policy.WorktreeGrantRelPath)
	raw, err := os.ReadFile(grantFile)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), `"builder"`, `"cto"`, 1)
	_ = os.Chmod(grantFile, 0o644)
	if err := os.WriteFile(grantFile, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}

	env := testEnvLookup(map[string]string{bsq.EnvGrantKeyPath: keyPath})
	var out bytes.Buffer
	payload := `{"cwd":"` + wt + `","tool_name":"Edit","tool_input":{"file_path":"a.go"}}`
	RunHook("pre-tool-use", strings.NewReader(payload), &out, "/dev/null", env)
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("expected tampered grant to fail closed, got %q", out.String())
	}

	// Latency budget (<15ms per call average across 50 evaluations).
	wt2, keyPath2 := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"internal/**"}, nil)
	env2 := testEnvLookup(map[string]string{bsq.EnvGrantKeyPath: keyPath2})
	okPayload := `{"cwd":"` + wt2 + `","tool_name":"Edit","tool_input":{"file_path":"internal/x.go"}}`
	start := time.Now()
	for i := 0; i < 50; i++ {
		out.Reset()
		RunHook("pre-tool-use", strings.NewReader(okPayload), &out, "/dev/null", env2)
	}
	perCall := time.Since(start) / 50
	if perCall >= 15*time.Millisecond {
		t.Fatalf("PreToolUse per-call latency %v exceeded 15ms budget", perCall)
	}
}

func TestPreToolUse_ClaudeBashEnvFlightdeckInjection(t *testing.T) {
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"**"}, nil)
	if _, err := session.WriteWorktreeEnvFile(wt, map[string]string{
		"BSQ_PORT_BASE":   "41200",
		"BSQ_SCRATCH_DIR": filepath.Join(t.TempDir(), "scratch"),
	}); err != nil {
		t.Fatal(err)
	}

	envNoPort := testEnvLookup(map[string]string{bsq.EnvGrantKeyPath: keyPath})
	var out bytes.Buffer
	payload := `{"cwd":"` + wt + `","tool_name":"Bash","tool_input":{"command":"go test ./...","description":"run tests"}}`
	RunHook("pre-tool-use", strings.NewReader(payload), &out, "/dev/null", envNoPort)

	var resp struct {
		HookSpecificOutput struct {
			HookEventName      string         `json:"hookEventName"`
			PermissionDecision string         `json:"permissionDecision"`
			UpdatedInput       map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal updatedInput %q: %v", out.String(), err)
	}
	cmd, _ := resp.HookSpecificOutput.UpdatedInput["command"].(string)
	if !strings.Contains(cmd, ".env.bsq") || !strings.HasSuffix(cmd, "&& go test ./...") {
		t.Fatalf("unexpected injected command: %q", cmd)
	}
	if resp.HookSpecificOutput.UpdatedInput["description"] != "run tests" {
		t.Fatalf("expected description field preserved in updatedInput, got %+v", resp.HookSpecificOutput.UpdatedInput)
	}

	// When BSQ_PORT_BASE is already set -> empty stdout.
	out.Reset()
	envWithPort := testEnvLookup(map[string]string{
		bsq.EnvGrantKeyPath: keyPath,
		"BSQ_PORT_BASE":     "41200",
	})
	RunHook("pre-tool-use", strings.NewReader(payload), &out, "/dev/null", envWithPort)
	if out.String() != "" {
		t.Fatalf("expected empty stdout when BSQ_PORT_BASE is already set, got %q", out.String())
	}

	// When command already sources .env.bsq -> empty stdout.
	out.Reset()
	alreadySourced := `{"cwd":"` + wt + `","tool_name":"Bash","tool_input":{"command":". ` + filepath.Join(wt, ".env.bsq") + ` && go test ./..."}}`
	RunHook("pre-tool-use", strings.NewReader(alreadySourced), &out, "/dev/null", envNoPort)
	if out.String() != "" {
		t.Fatalf("expected empty stdout when command already sources .env.bsq, got %q", out.String())
	}
}

func TestLifecycleHooks_SessionStartEnvFileResetBriefingAndCwdChanged(t *testing.T) {
	tmp := t.TempDir()
	claudeEnvFile := filepath.Join(tmp, "claude.env")
	briefingPath := filepath.Join(tmp, "reset-briefing.md")
	if err := os.WriteFile(briefingPath, []byte("## Recovery Briefing\nResume PR-2A"), 0o644); err != nil {
		t.Fatal(err)
	}

	env := testEnvLookup(map[string]string{
		"BSQ_ROLE":                  "orchestrator",
		"BSQ_SESSION":               "FD-Test",
		"CLAUDE_ENV_FILE":           claudeEnvFile,
		"BSQ_PORT_BASE":             "42000",
		"BSQ_PORT_STRIDE":           "20",
		"BSQ_WORKTREE_SLOT":         "1",
		"BSQ_PORT_HTTP":             "42000",
		"BSQ_PORT_MCP":              "42001",
		"BSQ_PORT_METRICS":          "42002",
		"BSQ_SCRATCH_DIR":           filepath.Join(tmp, "scratch"),
		"BSQ_RESET_BRIEFING":        briefingPath,
		"BSQ_MAX_PARALLEL_BUILDERS": "4",
	})

	var out bytes.Buffer
	RunHook("session-start", strings.NewReader(`{"cwd":"`+tmp+`"}`), &out, "/dev/null", env)

	// 1. $CLAUDE_ENV_FILE populated with plain export KEY='val'
	envContent, err := os.ReadFile(claudeEnvFile)
	if err != nil {
		t.Fatalf("read CLAUDE_ENV_FILE: %v", err)
	}
	if !strings.Contains(string(envContent), "export BSQ_PORT_BASE='42000'\n") {
		t.Fatalf("missing BSQ_PORT_BASE export in %q", string(envContent))
	}
	for _, wantExport := range []string{
		"export BSQ_WORKTREE_SLOT='1'\n",
		"export BSQ_PORT_HTTP='42000'\n",
		"export BSQ_PORT_MCP='42001'\n",
		"export BSQ_PORT_METRICS='42002'\n",
	} {
		if !strings.Contains(string(envContent), wantExport) {
			t.Fatalf("missing %q in %q", wantExport, string(envContent))
		}
	}

	// 2. Briefing injected once and atomically renamed to .injected.
	if !strings.Contains(out.String(), "Resume PR-2A") {
		t.Fatalf("expected reset briefing in session-start output, got %q", out.String())
	}
	if _, err := os.Stat(briefingPath); !os.IsNotExist(err) {
		t.Fatalf("expected original briefing path to be renamed away")
	}
	if _, err := os.Stat(briefingPath + ".injected"); err != nil {
		t.Fatalf("expected .injected briefing file: %v", err)
	}
	if !strings.Contains(out.String(), "BSQ_PORT_BASE=42000") {
		t.Fatalf("expected port advertisement in session-start output, got %q", out.String())
	}
	if !strings.Contains(out.String(), "BSQ_MAX_PARALLEL_BUILDERS): 4") {
		t.Fatalf("expected max parallel builders in session-start output, got %q", out.String())
	}

	// 3. CwdChanged (env-sync) writes exports to $CLAUDE_ENV_FILE.
	syncEnvFile := filepath.Join(tmp, "sync.env")
	wtDir := filepath.Join(tmp, "wt")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := session.WriteWorktreeEnvFile(wtDir, map[string]string{
		"BSQ_PORT_BASE":   "43000",
		"BSQ_SCRATCH_DIR": filepath.Join(tmp, "wt-scratch"),
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	RunHook("env-sync", strings.NewReader(`{"cwd":"`+wtDir+`"}`), &out, "/dev/null", testEnvLookup(map[string]string{
		"CLAUDE_ENV_FILE": syncEnvFile,
	}))
	syncContent, err := os.ReadFile(syncEnvFile)
	if err != nil {
		t.Fatalf("read syncEnvFile: %v", err)
	}
	if !strings.Contains(string(syncContent), "export BSQ_PORT_BASE='43000'\n") {
		t.Fatalf("expected BSQ_PORT_BASE export in env-sync, got %q", string(syncContent))
	}
}

func TestLifecycleHooks_SubagentStartStopFailureAndTeammateIdle(t *testing.T) {
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"internal/**"}, nil)
	tmp := t.TempDir()
	claudeEnvFile := filepath.Join(tmp, "must-not-exist.env")
	if _, err := session.WriteWorktreeEnvFile(wt, map[string]string{
		"BSQ_PORT_BASE":   "44000",
		"BSQ_SCRATCH_DIR": filepath.Join(tmp, "scratch"),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. SubagentStart: NEVER writes $CLAUDE_ENV_FILE; emits additionalContext.
	var out bytes.Buffer
	RunHook("subagent-start", strings.NewReader(`{"cwd":"`+wt+`"}`), &out, "/dev/null", testEnvLookup(map[string]string{
		bsq.EnvGrantKeyPath: keyPath,
		"CLAUDE_ENV_FILE":   claudeEnvFile,
	}))
	if _, err := os.Stat(claudeEnvFile); !os.IsNotExist(err) {
		t.Fatalf("SubagentStart MUST NOT write $CLAUDE_ENV_FILE")
	}
	if !strings.Contains(out.String(), `"hookEventName":"SubagentStart"`) ||
		!strings.Contains(out.String(), "BSQ_PORT_BASE=44000") ||
		!strings.Contains(out.String(), "role=builder") {
		t.Fatalf("unexpected SubagentStart output: %q", out.String())
	}

	// 2. SubagentStart with no context -> empty stdout.
	out.Reset()
	RunHook("subagent-start", strings.NewReader(`{"cwd":"`+tmp+`"}`), &out, "/dev/null", testEnvLookup(nil))
	if out.String() != "" {
		t.Fatalf("expected empty stdout when no SubagentStart context, got %q", out.String())
	}

	// 3. StopFailure: OSC 7501 state=error:app=claude + ledger EventEscalationOpened.
	ttyFile := filepath.Join(tmp, "tty")
	if err := os.WriteFile(ttyFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	RunHook("stop-failure", strings.NewReader(`{"cwd":"`+wt+`","error":"rate_limit"}`), &out, ttyFile, testEnvLookup(map[string]string{
		"BSQ_BACKEND": "claude",
		"BSQ_SESSION": "FD-Test",
	}))
	ttyBytes, _ := os.ReadFile(ttyFile)
	if !strings.Contains(string(ttyBytes), "state=error:app=claude") {
		t.Fatalf("expected OSC 7501 error sequence, got %q", string(ttyBytes))
	}
	store, _, err := ledger.Open(ledger.Options{Dir: bsq.ResolveLedgerDir(wt)})
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	envs, _, err := store.ReadAll()
	_ = store.Close()
	if err != nil || len(envs) == 0 || envs[len(envs)-1].Type != ledger.EventEscalationOpened {
		t.Fatalf("expected EventEscalationOpened in ledger, got %+v (err=%v)", envs, err)
	}

	// 4. TeammateIdle: OSC 7501 state=idle:app=claude + teammate state file.
	_ = os.WriteFile(ttyFile, nil, 0o644)
	stateHome := filepath.Join(tmp, "state")
	out.Reset()
	RunHook("teammate-idle", strings.NewReader(`{"name":"builder-1"}`), &out, ttyFile, testEnvLookup(map[string]string{
		"BSQ_BACKEND":    "claude",
		"XDG_STATE_HOME": stateHome,
	}))
	ttyBytes, _ = os.ReadFile(ttyFile)
	if !strings.Contains(string(ttyBytes), "state=idle:app=claude") {
		t.Fatalf("expected OSC 7501 idle sequence, got %q", string(ttyBytes))
	}
	if _, err := os.Stat(filepath.Join(stateHome, "bsq", "hooks", "teammate-builder-1.json")); err != nil {
		t.Fatalf("expected teammate idle state file: %v", err)
	}
}

func TestWorktreeCreateAndRemoveHooks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed (#281)")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(repo, "init")
	runGit(repo, "config", "user.email", "test@example.com")
	runGit(repo, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	stateHome := filepath.Join(tmp, "state")
	scratchRoot := filepath.Join(tmp, "scratch")
	keyPath := filepath.Join(tmp, "grant.key")
	if err := os.WriteFile(keyPath, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeEnvFile := filepath.Join(tmp, "must-not-exist.env")
	env := testEnvLookup(map[string]string{
		"XDG_STATE_HOME":    stateHome,
		bsq.EnvScratchRoot:  scratchRoot,
		bsq.EnvGrantKeyPath: keyPath,
		"BSQ_SESSION":       "FD-WT",
		"BSQ_RUN_ID":        "run-wt-1",
		"CLAUDE_ENV_FILE":   claudeEnvFile,
		"BSQ_PORT_STRIDE":   "20",
	})

	var out bytes.Buffer
	RunHook("worktree-create", strings.NewReader(`{"cwd":"`+repo+`","name":"feat-a"}`), &out, "/dev/null", env)

	wtOut := strings.TrimSpace(out.String())
	if wtOut == "" || !filepath.IsAbs(wtOut) {
		t.Fatalf("expected raw absolute worktree path on stdout, got %q", out.String())
	}
	if _, err := os.Stat(claudeEnvFile); !os.IsNotExist(err) {
		t.Fatalf("WorktreeCreate MUST NOT write $CLAUDE_ENV_FILE")
	}
	if _, err := os.Stat(filepath.Join(wtOut, ".env.bsq")); err != nil {
		t.Fatalf("expected .env.bsq in %s: %v", wtOut, err)
	}
	if _, err := os.Stat(filepath.Join(wtOut, policy.WorktreeGrantRelPath)); err != nil {
		t.Fatalf("expected worktree-grant.json in %s: %v", wtOut, err)
	}

	// Verify port lease was acquired and is released by worktree-remove.
	leases, err := session.ListPortLeases(session.PortLeaseOptions{Getenv: env})
	if err != nil || len(leases) != 1 {
		t.Fatalf("expected 1 port lease, got %d (err=%v)", len(leases), err)
	}
	out.Reset()
	RunHook("worktree-remove", strings.NewReader(`{"worktree_path":"`+wtOut+`"}`), &out, "/dev/null", env)
	leasesAfter, err := session.ListPortLeases(session.PortLeaseOptions{Getenv: env})
	if err != nil || len(leasesAfter) != 0 {
		t.Fatalf("expected 0 port leases after worktree-remove, got %d (err=%v)", len(leasesAfter), err)
	}
}

func TestPrepareCommitMsgTrailersAndInstall(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed (#281)")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	// 1. bsq.SanitiseTrailerValue strips CR, LF, and control chars.
	if got := bsq.SanitiseTrailerValue("run-1\r\n\x00\x1b\x7f"); got != "run-1" {
		t.Fatalf("SanitiseTrailerValue = %q, want %q", got, "run-1")
	}

	// 2. Real git repo + signed grant -> trailers injected.
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"**"}, nil)
	env := testEnvLookup(map[string]string{bsq.EnvGrantKeyPath: keyPath})
	msgFile := filepath.Join(wt, "COMMIT_EDITMSG")
	if err := os.WriteFile(msgFile, []byte("feat: add hook wiring\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Skip merge and squash.
	if err := RunPrepareCommitMsgHook(msgFile, "merge", "", wt, env); err != nil {
		t.Fatalf("merge skip error: %v", err)
	}
	if err := RunPrepareCommitMsgHook(msgFile, "squash", "", wt, env); err != nil {
		t.Fatalf("squash skip error: %v", err)
	}
	raw, _ := os.ReadFile(msgFile)
	if strings.Contains(string(raw), "BSQ-Run") || strings.Contains(string(raw), "FlightDeck-Run") {
		t.Fatalf("expected merge/squash to skip trailer injection, got %q", string(raw))
	}

	// Normal commit injects trailers via RunPrepareCommitMsgHook & RunHookWithArgs.
	if err := RunPrepareCommitMsgHook(msgFile, "message", "", wt, env); err != nil {
		t.Fatalf("RunPrepareCommitMsgHook: %v", err)
	}
	RunHookWithArgs("prepare-commit-msg", []string{msgFile, "message", ""}, strings.NewReader(""), &bytes.Buffer{}, "/dev/null", env)
	raw, _ = os.ReadFile(msgFile)
	text := string(raw)
	for _, want := range []string{
		"BSQ-Run: run-42",
		"BSQ-Role: builder",
		"BSQ-Task: task-1",
		"BSQ-Critic: critic-1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected trailer %q in:\n%s", want, text)
		}
	}

	// 3. InstallPrepareCommitMsgHook chains without clobbering existing hook.
	repoRoot := t.TempDir()
	hooksDir := filepath.Join(repoRoot, ".githooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingHook := filepath.Join(hooksDir, "prepare-commit-msg")
	if err := os.WriteFile(existingHook, []byte("#!/bin/sh\necho custom\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallPrepareCommitMsgHook(repoRoot, "/usr/local/bin/flightdeck"); err != nil {
		t.Fatalf("InstallPrepareCommitMsgHook: %v", err)
	}
	chained, err := os.ReadFile(filepath.Join(hooksDir, "prepare-commit-msg.local"))
	if err != nil || !strings.Contains(string(chained), "echo custom") {
		t.Fatalf("expected existing hook preserved at prepare-commit-msg.local, got %q (err=%v)", string(chained), err)
	}
	installed, err := os.ReadFile(existingHook)
	if err != nil || !strings.Contains(string(installed), "hook prepare-commit-msg") {
		t.Fatalf("expected wrapper hook installed, got %q (err=%v)", string(installed), err)
	}
}

func TestPreToolUseDualAdapter_PurePMAutonomy(t *testing.T) {
	wt := t.TempDir()
	env := testEnvLookup(map[string]string{
		"BSQ_ROLE": policy.RolePM,
	})

	// 1. Agy allow: gh issue create & gh api milestones
	for _, cmd := range []string{
		`gh issue create --title "Wave 2"`,
		`gh label create mod:cli`,
		`gh api repos/gofastercloud/bordersquirrel/milestones -X POST -f title="v0.5.0"`,
		`flightdeck fleet status --project Alpha`,
	} {
		var out bytes.Buffer
		payload := `{"cwd":` + `"` + wt + `"` + `,"toolCall":{"name":"run_command","args":{"CommandLine":` + mustJSONString(cmd) + `}}}`
		RunHook("pre-tool-use", strings.NewReader(payload), &out, "/dev/null", env)
		if out.String() != "{}\n" {
			t.Fatalf("agy PM allow %q = %q, want \"{}\\\\n\"", cmd, out.String())
		}
	}

	// 2. Agy deny: gh pr merge & edit_file
	for _, payload := range []string{
		`{"cwd":` + `"` + wt + `"` + `,"toolCall":{"name":"run_command","args":{"CommandLine":"gh pr merge 12 --squash"}}}`,
		`{"cwd":` + `"` + wt + `"` + `,"toolCall":{"name":"edit_file","args":{"Path":"README.md"}}}`,
	} {
		var out bytes.Buffer
		RunHook("pre-tool-use", strings.NewReader(payload), &out, "/dev/null", env)
		var resp map[string]string
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal agy PM deny %q: %v", out.String(), err)
		}
		if resp["decision"] != "deny" {
			t.Fatalf("expected agy PM deny for %s, got %+v", payload, resp)
		}
	}

	// 3. Claude allow -> empty stdout
	var claudeOut bytes.Buffer
	claudeAllow := `{"session_id":"s1","hook_event_name":"PreToolUse","cwd":` + `"` + wt + `"` + `,"tool_name":"Bash","tool_input":{"command":"gh issue edit 5 --add-label dispatched"}}`
	RunHook("pre-tool-use", strings.NewReader(claudeAllow), &claudeOut, "/dev/null", env)
	if claudeOut.String() != "" {
		t.Fatalf("claude PM allow = %q, want empty stdout", claudeOut.String())
	}

	// 4. Claude deny -> permissionDecision == "deny"
	claudeOut.Reset()
	claudeDeny := `{"session_id":"s1","hook_event_name":"PreToolUse","cwd":` + `"` + wt + `"` + `,"tool_name":"Bash","tool_input":{"command":"gh pr merge 5"}}`
	RunHook("pre-tool-use", strings.NewReader(claudeDeny), &claudeOut, "/dev/null", env)
	var claudeResp struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(claudeOut.Bytes(), &claudeResp); err != nil {
		t.Fatalf("unmarshal claude PM deny %q: %v", claudeOut.String(), err)
	}
	if claudeResp.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("expected claude PM deny, got %+v", claudeResp)
	}
}

func TestHookBSQEnvOnly(t *testing.T) {
	wt := t.TempDir()
	env := func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return policy.RolePM
		case "BSQ_BACKEND":
			return "claude"
		case "FLIGHTDECK_ROLE":
			return policy.RoleBuilder // legacy FLIGHTDECK_ROLE must be ignored
		case "FLIGHTDECK_BACKEND":
			return "agy" // legacy FLIGHTDECK_BACKEND must be ignored
		default:
			return ""
		}
	}
	var out bytes.Buffer
	denyPayload := `{"session_id":"s1","hook_event_name":"PreToolUse","cwd":` + `"` + wt + `"` + `,"tool_name":"Bash","tool_input":{"command":"gh pr merge 5"}}`
	RunHook("pre-tool-use", strings.NewReader(denyPayload), &out, "/dev/null", env)
	var claudeResp struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &claudeResp); err != nil {
		t.Fatalf("unmarshal claude PM deny with BSQ_* env %q: %v", out.String(), err)
	}
	if claudeResp.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("expected claude PM deny via BSQ_ROLE/BSQ_BACKEND, got %+v", claudeResp)
	}
}

func TestSessionStartMaxParallelBuildersYOLO(t *testing.T) {
	t.Run("YOLO default emits 6", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("HOME", tmp)
		t.Setenv("XDG_STATE_HOME", tmp)
		env := testEnvLookup(map[string]string{
			"HOME":        tmp,
			"BSQ_ROLE":    "orchestrator",
			"BSQ_SESSION": "BS-Test",
			"BSQ_YOLO":    "1",
		})
		var out bytes.Buffer
		RunHook("session-start", strings.NewReader(`{"cwd":"`+tmp+`"}`), &out, "/dev/null", env)
		if !strings.Contains(out.String(), "Max parallel builders (BSQ_MAX_PARALLEL_BUILDERS): 6.") {
			t.Fatalf("expected YOLO default 6 in session-start output, got %q", out.String())
		}
	})

	t.Run("non-YOLO default emits 2", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("HOME", tmp)
		t.Setenv("XDG_STATE_HOME", tmp)
		env := testEnvLookup(map[string]string{
			"HOME":        tmp,
			"BSQ_ROLE":    "orchestrator",
			"BSQ_SESSION": "BS-Test",
		})
		var out bytes.Buffer
		RunHook("session-start", strings.NewReader(`{"cwd":"`+tmp+`"}`), &out, "/dev/null", env)
		if !strings.Contains(out.String(), "Max parallel builders (BSQ_MAX_PARALLEL_BUILDERS): 2.") {
			t.Fatalf("expected non-YOLO default 2 in session-start output, got %q", out.String())
		}
	})

	t.Run("env override in YOLO emits configured value", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("HOME", tmp)
		t.Setenv("XDG_STATE_HOME", tmp)
		env := testEnvLookup(map[string]string{
			"HOME":                      tmp,
			"BSQ_ROLE":                  "orchestrator",
			"BSQ_SESSION":               "BS-Test",
			"BSQ_YOLO":                  "1",
			"BSQ_MAX_PARALLEL_BUILDERS": "4",
		})
		var out bytes.Buffer
		RunHook("session-start", strings.NewReader(`{"cwd":"`+tmp+`"}`), &out, "/dev/null", env)
		if !strings.Contains(out.String(), "Max parallel builders (BSQ_MAX_PARALLEL_BUILDERS): 4.") {
			t.Fatalf("expected BSQ_MAX_PARALLEL_BUILDERS=4 in session-start output, got %q", out.String())
		}
	})
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestTruncateHookOutput(t *testing.T) {
	if got := TruncateHookOutput("hello", 10); got != "hello" {
		t.Fatalf("under-limit output altered: %q", got)
	}
	got := TruncateHookOutput("abcdefghij", 4)
	if !strings.HasPrefix(got, "abcd\n... [truncated 6 bytes]") {
		t.Fatalf("unexpected truncated output: %q", got)
	}
	// Multi-byte UTF-8 rune ("€" is 3 bytes) must not be split mid-rune.
	utf8Input := "ab€cd"
	gotUTF8 := TruncateHookOutput(utf8Input, 3)
	if !strings.HasPrefix(gotUTF8, "ab\n... [truncated ") {
		t.Fatalf("expected UTF-8 boundary cut before €, got %q", gotUTF8)
	}
}

type hookFakeSemVerProber struct {
	state policy.SemVerRepoState
	err   error
}

func (f hookFakeSemVerProber) ProbeRepo(_ string) (policy.SemVerRepoState, error) {
	return f.state, f.err
}

func TestRunPreToolUseHookWithDeps_SemVerGuard(t *testing.T) {
	prober := hookFakeSemVerProber{
		state: policy.SemVerRepoState{
			Branch:    "main",
			Dirty:     false,
			LatestTag: "v1.3.0",
			CommitsSince: []semver.Commit{
				{Hash: "abc", Subject: "feat(cli): add release command"},
			},
		},
	}

	t.Run("blocks under-bump in PreToolUse", func(t *testing.T) {
		var out bytes.Buffer
		p := hookPayload{
			HookEventName: "PreToolUse",
			ToolName:      "Bash",
			ToolInput:     map[string]any{"command": "git tag v1.3.1"},
			Cwd:           t.TempDir(),
		}
		runPreToolUseHookWithDeps(p, &out, testEnvLookup(nil), hookDeps{
			workdir:      p.Cwd,
			now:          time.Now,
			semverProber: prober,
		})
		if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), "under-bumps") {
			t.Fatalf("expected deny with under-bumps reason, got %s", out.String())
		}
	})

	t.Run("allows valid minor bump in PreToolUse", func(t *testing.T) {
		var out bytes.Buffer
		p := hookPayload{
			HookEventName: "PreToolUse",
			ToolName:      "Bash",
			ToolInput:     map[string]any{"command": "bsq gh release create v1.4.0"},
			Cwd:           t.TempDir(),
		}
		runPreToolUseHookWithDeps(p, &out, testEnvLookup(nil), hookDeps{
			workdir:      p.Cwd,
			now:          time.Now,
			semverProber: prober,
		})
		if strings.Contains(out.String(), "deny") {
			t.Fatalf("expected allow for v1.4.0, got %s", out.String())
		}
	})
}
