package bsq

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolveBackend(t *testing.T) {
	t.Setenv("FLIGHTDECK_BACKEND", "")
	got, err := ResolveBackend("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != BackendAgy {
		t.Fatalf("got %q, want %q", got, BackendAgy)
	}

	t.Setenv("FLIGHTDECK_BACKEND", "claude")
	got, err = ResolveBackend("")
	if err != nil {
		t.Fatalf("unexpected error from env: %v", err)
	}
	if got != BackendClaude {
		t.Fatalf("got %q, want %q", got, BackendClaude)
	}

	// Explicit flag overrides env var (and is case-insensitive).
	got, err = ResolveBackend("AGY")
	if err != nil {
		t.Fatalf("unexpected error overriding env: %v", err)
	}
	if got != BackendAgy {
		t.Fatalf("got %q, want %q", got, BackendAgy)
	}

	if _, err := ResolveBackend("codex"); err == nil {
		t.Fatal("expected error for invalid backend")
	}
}

func TestDefaultModelsForBackend(t *testing.T) {
	cos, cto, worker := DefaultModelsForBackend(BackendClaude)
	if cos != "sonnet" || cto != "opus" || worker != "sonnet" {
		t.Fatalf("claude models = (%q, %q, %q), want (sonnet, opus, sonnet)", cos, cto, worker)
	}

	cos, cto, worker = DefaultModelsForBackend(BackendAgy)
	if cos != "Gemini 4 Neon (Medium)" || cto != "gemini-4-neon-high" || worker != "gemini-4-hydrogen-medium" {
		t.Fatalf("agy models = (%q, %q, %q)", cos, cto, worker)
	}
}

func TestCheckClaudeAgentTeams(t *testing.T) {
	okLookPath := func(name string) (string, error) {
		if name == "claude" {
			return "/usr/local/bin/claude", nil
		}
		return "", errors.New("not found")
	}

	// 1. Missing claude binary.
	err := CheckClaudeAgentTeams(
		func(string) (string, error) { return "", errors.New("executable file not found") },
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "Agent Teams") || !strings.Contains(err.Error(), "zero fallback") {
		t.Fatalf("expected explicit Agent Teams / no-fallback error, got: %v", err)
	}

	// 2. claude --help fails.
	err = CheckClaudeAgentTeams(okLookPath, func(string, ...string) ([]byte, error) {
		return []byte("boom"), errors.New("exit status 1")
	})
	if err == nil || !strings.Contains(err.Error(), "--teammate-mode") {
		t.Fatalf("expected error mentioning --teammate-mode, got: %v", err)
	}

	// 3. claude --help lacks --teammate-mode.
	err = CheckClaudeAgentTeams(okLookPath, func(string, ...string) ([]byte, error) {
		return []byte("Usage: claude [options]\n  --model <model>\n"), nil
	})
	if err == nil || !strings.Contains(err.Error(), "upgrade") || !strings.Contains(err.Error(), "Agent Teams") || !strings.Contains(err.Error(), "zero fallback") {
		t.Fatalf("expected upgrade/Agent Teams/no-fallback error, got: %v", err)
	}

	// 4. claude --help includes --teammate-mode.
	err = CheckClaudeAgentTeams(okLookPath, func(string, ...string) ([]byte, error) {
		return []byte("Usage: claude [options]\n  --teammate-mode <mode>\n"), nil
	})
	if err != nil {
		t.Fatalf("expected nil error when --teammate-mode is present, got: %v", err)
	}
}

func TestBuildClaudeLaunchArgsAndUpOrchestratorArgs(t *testing.T) {
	rulesPath := "/tmp/home/.claude/flightdeck-cos.md"
	launch := BuildClaudeLaunchArgs("sonnet", rulesPath)
	wantLaunch := []string{
		"claude",
		"--model", "sonnet",
		"--teammate-mode", "in-process",
		"--disallowedTools", "Edit,Write,NotebookEdit",
		"--append-system-prompt-file", rulesPath,
	}
	if !reflect.DeepEqual(launch, wantLaunch) {
		t.Fatalf("BuildClaudeLaunchArgs() = %v, want %v", launch, wantLaunch)
	}

	claudeUp := BuildUpOrchestratorArgs("FD-App", "/repo", BackendClaude, "sonnet", "opus", "sonnet", "http://127.0.0.1:8080", rulesPath, MergePolicyCIGreen)
	wantClaudeUp := []string{
		"new", "FD-App",
		"--window", "FD-App",
		"--cwd", "/repo",
		"--json",
		"--env", "FLIGHTDECK_BACKEND=claude",
		"--env", "FLIGHTDECK_SESSION=FD-App",
		"--env", "FLIGHTDECK_ROLE=orchestrator",
		"--env", "FLIGHTDECK_MERGE_POLICY=ci-green",
		"--env", "FLIGHTDECK_COS_MODEL=sonnet",
		"--env", "FLIGHTDECK_CTO_MODEL=opus",
		"--env", "FLIGHTDECK_WORKER_MODEL=sonnet",
		"--env", "BLINKT_ADDR=http://127.0.0.1:8080",
		"--env", "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1",
		"--",
		"claude",
		"--model", "sonnet",
		"--teammate-mode", "in-process",
		"--disallowedTools", "Edit,Write,NotebookEdit",
		"--append-system-prompt-file", rulesPath,
	}
	if !reflect.DeepEqual(claudeUp, wantClaudeUp) {
		t.Fatalf("BuildUpOrchestratorArgs(claude) =\n  %v\nwant\n  %v", claudeUp, wantClaudeUp)
	}

	agyUp := BuildUpOrchestratorArgs("FD-App", "/repo", BackendAgy, "Gemini 4 Neon (Medium)", "gemini-4-neon-high", "gemini-4-hydrogen-medium", "", "", "")
	wantAgyUp := []string{
		"new", "FD-App",
		"--window", "FD-App",
		"--cwd", "/repo",
		"--json",
		"--env", "FLIGHTDECK_BACKEND=agy",
		"--env", "FLIGHTDECK_SESSION=FD-App",
		"--env", "FLIGHTDECK_ROLE=orchestrator",
		"--env", "FLIGHTDECK_MERGE_POLICY=auto",
		"--env", "FLIGHTDECK_COS_MODEL=Gemini 4 Neon (Medium)",
		"--env", "FLIGHTDECK_CTO_MODEL=gemini-4-neon-high",
		"--env", "FLIGHTDECK_WORKER_MODEL=gemini-4-hydrogen-medium",
		"--",
		"agy", "--model", "Gemini 4 Neon (Medium)",
	}
	if !reflect.DeepEqual(agyUp, wantAgyUp) {
		t.Fatalf("BuildUpOrchestratorArgs(agy) =\n  %v\nwant\n  %v", agyUp, wantAgyUp)
	}
}

func TestMergeClaudeSettings(t *testing.T) {
	// 1. Fresh creation.
	out, err := MergeClaudeSettings(nil, "/usr/local/bin/flightdeck")
	if err != nil {
		t.Fatalf("fresh MergeClaudeSettings failed: %v", err)
	}
	if !strings.HasSuffix(string(out), "\n") {
		t.Fatal("expected trailing newline")
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("invalid output JSON: %v", err)
	}
	envMap := parsed["env"].(map[string]any)
	if envMap["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] != "1" {
		t.Fatalf("missing Agent Teams env var: %+v", envMap)
	}

	// 2. Preserves existing root keys, env keys, and unrelated hooks; updates FlightDeck hooks in place.
	existing := []byte(`{
  "theme": "dark",
  "env": {
    "CUSTOM_VAR": "keep-me"
  },
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "user-guard"}]}
    ],
    "UserPromptSubmit": [
      {"matcher": "", "hooks": [{"type": "command", "command": "user-prompt-logger"}]},
      {"matcher": "", "hooks": [{"type": "command", "command": "/old/flightdeck hook working"}]}
    ],
    "Stop": [
      {"matcher": "", "hooks": [{"type": "command", "command": "user-stop-logger"}]}
    ]
  }
}`)
	merged, err := MergeClaudeSettings(existing, "/new/bin/flightdeck")
	if err != nil {
		t.Fatalf("merge existing failed: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(merged, &m); err != nil {
		t.Fatalf("unmarshal merged: %v", err)
	}
	if m["theme"] != "dark" {
		t.Fatalf("lost root key theme: %+v", m)
	}
	mEnv := m["env"].(map[string]any)
	if mEnv["CUSTOM_VAR"] != "keep-me" || mEnv["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] != "1" {
		t.Fatalf("unexpected env map: %+v", mEnv)
	}
	mHooks := m["hooks"].(map[string]any)
	preTool := mHooks["PreToolUse"].([]any)
	if len(preTool) != 2 {
		t.Fatalf("expected 2 PreToolUse entries (user + flightdeck), got %d: %+v", len(preTool), preTool)
	}
	ups := mHooks["UserPromptSubmit"].([]any)
	if len(ups) != 2 {
		t.Fatalf("expected 2 UserPromptSubmit entries (user + updated flightdeck), got %d: %+v", len(ups), ups)
	}
	updatedCmd := ups[1].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if updatedCmd != "/new/bin/flightdeck hook working" {
		t.Fatalf("expected updated command in place, got %q", updatedCmd)
	}
	stops := mHooks["Stop"].([]any)
	if len(stops) != 2 {
		t.Fatalf("expected 2 Stop entries, got %d: %+v", len(stops), stops)
	}

	// Verify all 8 default hooks and matcher rules (omitting WorktreeCreate/WorktreeRemove).
	withMatcher := []string{"SessionStart", "PreToolUse", "StopFailure", "SubagentStart"}
	for _, ev := range withMatcher {
		entries, ok := mHooks[ev].([]any)
		if !ok || len(entries) == 0 {
			t.Fatalf("missing hook %s", ev)
		}
		last := entries[len(entries)-1].(map[string]any)
		if val, has := last["matcher"]; !has || val != "" {
			t.Fatalf("expected %s to have matcher:\"\", got %+v", ev, last)
		}
	}
	withoutMatcher := []string{"UserPromptSubmit", "Stop", "TeammateIdle", "CwdChanged"}
	for _, ev := range withoutMatcher {
		entries, ok := mHooks[ev].([]any)
		if !ok || len(entries) == 0 {
			t.Fatalf("missing hook %s", ev)
		}
		last := entries[len(entries)-1].(map[string]any)
		if _, has := last["matcher"]; has {
			t.Fatalf("expected %s to omit matcher key, got %+v", ev, last)
		}
	}
	if _, has := mHooks["WorktreeCreate"]; has {
		t.Fatalf("did not expect WorktreeCreate in default MergeClaudeSettings")
	}
	if _, has := mHooks["WorktreeRemove"]; has {
		t.Fatalf("did not expect WorktreeRemove in default MergeClaudeSettings")
	}

	// 2b. Opt-in worktree hooks.
	wtMerged, err := MergeClaudeSettingsWithWorktreeHooks(nil, "/new/bin/flightdeck", true)
	if err != nil {
		t.Fatalf("MergeClaudeSettingsWithWorktreeHooks failed: %v", err)
	}
	var wtParsed map[string]any
	if err := json.Unmarshal(wtMerged, &wtParsed); err != nil {
		t.Fatalf("unmarshal wtMerged: %v", err)
	}
	wtHooks := wtParsed["hooks"].(map[string]any)
	for _, ev := range []string{"WorktreeCreate", "WorktreeRemove"} {
		entries, ok := wtHooks[ev].([]any)
		if !ok || len(entries) != 1 {
			t.Fatalf("expected 1 %s entry, got %+v", ev, wtHooks[ev])
		}
		if _, has := entries[0].(map[string]any)["matcher"]; has {
			t.Fatalf("expected %s to omit matcher key", ev)
		}
	}

	// 3. Refuses invalid JSON.
	if _, err := MergeClaudeSettings([]byte("{not json"), "/bin/flightdeck"); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestInstallClaude(t *testing.T) {
	home := t.TempDir()

	// Seed ~/.agents/skills/rex when setupRexSkill is called.
	setupCalled := false
	setupRexSkill := func() {
		setupCalled = true
		rexDir := filepath.Join(home, ".agents", "skills", "rex")
		_ = os.MkdirAll(rexDir, 0o755)
		_ = os.WriteFile(filepath.Join(rexDir, "SKILL.md"), []byte("# rex skill\n"), 0o644)
	}

	if err := InstallClaude(home, "/opt/bin/flightdeck", setupRexSkill); err != nil {
		t.Fatalf("InstallClaude first run failed: %v", err)
	}
	if !setupCalled {
		t.Fatal("expected setupRexSkill to be called when SKILL.md is absent")
	}

	// Idempotent second run with updated selfBin.
	setupCalled = false
	if err := InstallClaude(home, "/opt/bin/flightdeck-v2", setupRexSkill); err != nil {
		t.Fatalf("InstallClaude second run failed: %v", err)
	}
	if setupCalled {
		t.Fatal("did not expect setupRexSkill to be called when SKILL.md already exists")
	}

	settingsBytes, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(settingsBytes, &parsed); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	hooks := parsed["hooks"].(map[string]any)
	if got := len(hooks["UserPromptSubmit"].([]any)); got != 1 {
		t.Fatalf("expected 1 UserPromptSubmit hook after 2 installs, got %d", got)
	}
	if got := len(hooks["Stop"].([]any)); got != 1 {
		t.Fatalf("expected 1 Stop hook after 2 installs, got %d", got)
	}
	cmd := hooks["UserPromptSubmit"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if cmd != "/opt/bin/flightdeck-v2 hook working" {
		t.Fatalf("expected updated command, got %q", cmd)
	}

	// Verify CoS rules file.
	cosBytes, err := os.ReadFile(filepath.Join(home, ".claude", "flightdeck-cos.md"))
	if err != nil {
		t.Fatalf("read flightdeck-cos.md: %v", err)
	}
	cosText := string(cosBytes)
	for _, want := range []string{
		"Agent Teams",
		"Approved by CTO",
		"Hard Boundary",
		"one builder = one git worktree",
		"4-line Escalation Card",
		"Why this needs your approval",
		"Blast radius",
		"Verification status",
		"Decision needed & CTO recommendation",
		"[escalate]",
		"[approval]",
		"[resolved]",
		"[approved]",
		"[done]",
		"15 minutes",
		"[status]",
		"epic: <short-name>",
		"status: on_track | at_risk | blocked",
		"active: [<worker>: <task>]",
		"done: [<PR# or milestone>]",
		"next: <next concrete step>",
		"risks: [<blocker/drift or none>]",
		"no idle heartbeat spam",
		"Lean CI & local",
		"pre-push",
		"core.hooksPath",
		"lightweight",
		"cannot afford to fail",
		"--delete-branch",
		"ARM64",
		".githooks/pre-push",
		"bsq clip --set",
		"bsq verify-and-land",
		"BSQ_COS_WARN_CTX",
		"Lean-CTO & Adversarial Reviewer (Critic)",
		"architecture, worker recruitment/briefing, and final approval/merge ONLY",
		"zero-context Critics",
		`workspace: "inherit"`,
		"gh pr diff",
		"6-axis Critic Review Rubric",
		"BLOCKING",
		"ADVISORY",
		".flightdeck/critic-rubric.md",
		"FLIGHTDECK_CRITIC_RUBRIC",
	} {
		if !strings.Contains(cosText, want) {
			t.Errorf("flightdeck-cos.md missing %q", want)
		}
	}

	// Verify Rex skill symlink.
	linkTarget, err := os.Readlink(filepath.Join(home, ".claude", "skills", "rex"))
	if err != nil {
		t.Fatalf("expected rex skill symlink: %v", err)
	}
	wantTarget := filepath.Join(home, ".agents", "skills", "rex")
	if linkTarget != wantTarget {
		t.Fatalf("symlink target = %q, want %q", linkTarget, wantTarget)
	}

	// Refuses invalid JSON in existing settings.json.
	_ = os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte("{invalid"), 0o644)
	if err := InstallClaude(home, "/opt/bin/flightdeck", nil); err == nil {
		t.Fatal("expected InstallClaude to fail on invalid settings.json")
	}
}

func TestRunHookOSC7501BackendApp(t *testing.T) {
	ttyFile := filepath.Join(t.TempDir(), "tty")
	_ = os.WriteFile(ttyFile, nil, 0o644)

	var out bytes.Buffer
	RunHook("working", strings.NewReader(`{}`), &out, ttyFile, func(k string) string {
		if k == "FLIGHTDECK_BACKEND" {
			return "claude"
		}
		return ""
	})
	ttyBytes, _ := os.ReadFile(ttyFile)
	if !strings.Contains(string(ttyBytes), "\033]7501;state=working:app=claude\033\\") {
		t.Fatalf("expected app=claude in OSC 7501 output, got %q", string(ttyBytes))
	}
}

func TestBuildClaudeLaunchArgsWithYOLO(t *testing.T) {
	base := BuildClaudeLaunchArgs("sonnet", "/tmp/cos.md")
	noYOLO := BuildClaudeLaunchArgsWithYOLO("sonnet", "/tmp/cos.md", false)
	if !reflect.DeepEqual(base, noYOLO) {
		t.Fatalf("yolo=false mismatch: got %v, want %v", noYOLO, base)
	}
	withYOLO := BuildClaudeLaunchArgsWithYOLO("sonnet", "/tmp/cos.md", true)
	if len(withYOLO) != len(base)+1 || withYOLO[len(withYOLO)-1] != "--dangerously-skip-permissions" {
		t.Fatalf("expected --dangerously-skip-permissions appended, got %v", withYOLO)
	}
	if !containsArgPair(withYOLO, "--disallowedTools", "Edit,Write,NotebookEdit") {
		t.Fatalf("expected --disallowedTools preserved, got %v", withYOLO)
	}
}

func TestBuildUpOrchestratorArgsWithYOLO(t *testing.T) {
	agyArgs := BuildUpOrchestratorArgsWithYOLO("FD-Demo", "/tmp/demo", BackendAgy, "cos", "cto", "worker", "", "", MergePolicyAuto, true)
	if !containsArgPair(agyArgs, "--env", "FLIGHTDECK_YOLO=1") {
		t.Fatalf("agy: expected --env FLIGHTDECK_YOLO=1 in %v", agyArgs)
	}
	if !containsArg(agyArgs, "--dangerously-skip-permissions") {
		t.Fatalf("agy: expected --dangerously-skip-permissions in %v", agyArgs)
	}

	claudeArgs := BuildUpOrchestratorArgsWithYOLO("FD-Demo", "/tmp/demo", BackendClaude, "sonnet", "opus", "sonnet", "", "/tmp/cos.md", MergePolicyAuto, true)
	if !containsArgPair(claudeArgs, "--env", "FLIGHTDECK_YOLO=1") {
		t.Fatalf("claude: expected --env FLIGHTDECK_YOLO=1 in %v", claudeArgs)
	}
	if !containsArg(claudeArgs, "--dangerously-skip-permissions") {
		t.Fatalf("claude: expected --dangerously-skip-permissions in %v", claudeArgs)
	}
}

func TestClaudeCosRulesYOLO(t *testing.T) {
	home := t.TempDir()
	p, err := EnsureClaudeCosRules(home)
	if err != nil {
		t.Fatalf("EnsureClaudeCosRules: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read claude cos rules: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"## YOLO Mode (`FLIGHTDECK_YOLO=1`)",
		"Zero escalations",
		"Approved by CTO",
		"git push --force",
		"git reset --hard",
		"## Project PM Reporting (`FLIGHTDECK_PROJECT`)",
		"BS-PM-$FLIGHTDECK_PROJECT",
		"bsq fleet send --project $FLIGHTDECK_PROJECT BS-PM-$FLIGHTDECK_PROJECT",
		"[blocked]",
		"Never finish a PM-dispatched task silently",
		"bsq fleet read --unread --mark-read",
		"bsq fleet board",
		"leader `b`",
		"bsq gh",
		"default `6` in YOLO mode vs `2` in normal mode",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("claude cos rules missing %q", want)
		}
	}
}

func TestInstallClaudeSymlinkResolution(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	realBin := filepath.Join(binDir, "flightdeck-real")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	symBin := filepath.Join(binDir, "flightdeck-link")
	if err := os.Symlink(realBin, symBin); err != nil {
		t.Fatal(err)
	}
	resolvedReal, err := filepath.EvalSymlinks(realBin)
	if err != nil {
		t.Fatal(err)
	}

	if err := InstallClaude(home, symBin, func() {}); err != nil {
		t.Fatalf("InstallClaude error = %v", err)
	}
	settingsBytes, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settingsBytes), resolvedReal+" hook pre-tool-use") {
		t.Fatalf("expected symlinked selfBin to resolve to %q in settings.json, got:\n%s", resolvedReal, string(settingsBytes))
	}
}

func TestBuildUpOrchestratorArgsWithEnv(t *testing.T) {
	args := BuildUpOrchestratorArgsWithEnv(
		"FD-Demo",
		"/tmp/repo",
		BackendClaude,
		"sonnet",
		"opus",
		"haiku",
		"",
		"/tmp/cos.md",
		MergePolicyAuto,
		false,
		map[string]string{
			"FLIGHTDECK_PORT_BASE":   "41000",
			"FLIGHTDECK_SCRATCH_DIR": "/tmp/scratch",
		},
	)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--env FLIGHTDECK_PORT_BASE=41000") {
		t.Fatalf("missing FLIGHTDECK_PORT_BASE in %v", args)
	}
	if !strings.Contains(joined, "--env FLIGHTDECK_SCRATCH_DIR=/tmp/scratch") {
		t.Fatalf("missing FLIGHTDECK_SCRATCH_DIR in %v", args)
	}
}

func TestResolveBackendACPAndLaunchArgs(t *testing.T) {
	t.Setenv("BSQ_BACKEND", "")
	t.Setenv("FLIGHTDECK_BACKEND", "")

	got, err := ResolveBackend("ACP")
	if err != nil || got != BackendACP {
		t.Fatalf("ResolveBackend(ACP) = (%q, %v), want (%q, nil)", got, err, BackendACP)
	}

	t.Setenv("BSQ_BACKEND", "acp")
	got, err = ResolveBackend("")
	if err != nil || got != BackendACP {
		t.Fatalf("ResolveBackend(env acp) = (%q, %v), want (%q, nil)", got, err, BackendACP)
	}

	cos, cto, worker := DefaultModelsForBackend(BackendACP)
	if cos == "" || cto == "" || worker == "" {
		t.Fatalf("DefaultModelsForBackend(BackendACP) returned empty model: (%q, %q, %q)", cos, cto, worker)
	}

	defaultArgs := BuildACPLaunchArgs("/repo/wt", "")
	wantDefault := []string{"opencode", "acp", "--cwd", "/repo/wt"}
	if !reflect.DeepEqual(defaultArgs, wantDefault) {
		t.Fatalf("BuildACPLaunchArgs default = %v, want %v", defaultArgs, wantDefault)
	}

	customArgs := BuildACPLaunchArgs("/repo/wt", "custom-acp --flag")
	wantCustom := []string{"custom-acp", "--flag", "--cwd", "/repo/wt"}
	if !reflect.DeepEqual(customArgs, wantCustom) {
		t.Fatalf("BuildACPLaunchArgs custom = %v, want %v", customArgs, wantCustom)
	}

	explicitCwdArgs := BuildACPLaunchArgs("/repo/wt", "opencode acp --cwd /override")
	wantExplicitCwd := []string{"opencode", "acp", "--cwd", "/override"}
	if !reflect.DeepEqual(explicitCwdArgs, wantExplicitCwd) {
		t.Fatalf("BuildACPLaunchArgs explicit --cwd = %v, want %v", explicitCwdArgs, wantExplicitCwd)
	}

	agyArgs := BuildAgyACPLaunchArgs()
	wantAgy := []string{"agy", "acp", "--sandbox", "--disable-telemetry"}
	if !reflect.DeepEqual(agyArgs, wantAgy) {
		t.Fatalf("BuildAgyACPLaunchArgs = %v, want %v", agyArgs, wantAgy)
	}

	agyCustom := BuildACPLaunchArgs("/repo/wt", "agy acp --agent custom-agent --agent=other")
	if !reflect.DeepEqual(agyCustom, wantAgy) {
		t.Fatalf("BuildACPLaunchArgs(agy acp --agent ...) = %v, want %v", agyCustom, wantAgy)
	}
	if HasAgentFlag(agyCustom) {
		t.Fatalf("HasAgentFlag(%v) = true, want false", agyCustom)
	}
	if !HasAgentFlag([]string{"agy", "acp", "--agent=foo"}) {
		t.Fatal("HasAgentFlag(--agent=foo) = false, want true")
	}
}

func TestWriteAgyGeminiSettingsIsolated(t *testing.T) {
	personalHome := t.TempDir()
	isolatedHome := t.TempDir()
	t.Setenv("HOME", personalHome)

	settingsPath, err := WriteAgyGeminiSettings(isolatedHome)
	if err != nil {
		t.Fatalf("WriteAgyGeminiSettings: %v", err)
	}
	wantPath := filepath.Join(isolatedHome, ".gemini", "settings.json")
	if settingsPath != wantPath {
		t.Fatalf("settingsPath = %q, want %q", settingsPath, wantPath)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read isolated settings: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal isolated settings: %v", err)
	}
	if parsed["modelProvider"] != "gemini" {
		t.Fatalf("modelProvider = %v, want gemini", parsed["modelProvider"])
	}
	if _, err := os.Stat(filepath.Join(personalHome, ".gemini", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("personal HOME/.gemini/settings.json must not be created or mutated")
	}
}
