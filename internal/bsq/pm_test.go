package bsq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDerivePMSessionName(t *testing.T) {
	if got := DerivePMSessionName("custom-pm", "alpha"); got != "custom-pm" {
		t.Fatalf("explicit override = %q, want custom-pm", got)
	}
	if got := DerivePMSessionName("", "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("default = %q, want BS-PM-alpha", got)
	}
	if got := DerivePMSessionName("  ", "my-proj_1.0"); got != "BS-PM-my-proj_1.0" {
		t.Fatalf("sanitised = %q, want BS-PM-my-proj_1.0", got)
	}
	if got := DerivePMSessionName("", ""); got != "BS-PM-workspace" {
		t.Fatalf("empty fallback = %q, want BS-PM-workspace", got)
	}
}

func TestCheckSinglePMGuardrail(t *testing.T) {
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	writeMeta := func(m SessionMeta) {
		t.Helper()
		if err := writeSessionMetaToDir(stateDir, m); err != nil {
			t.Fatalf("writeSessionMetaToDir: %v", err)
		}
	}

	writeMeta(SessionMeta{
		Session: "FD-Api",
		Project: "alpha",
		Role:    "orchestrator",
		Repos:   []string{"org/api"},
	})
	writeMeta(SessionMeta{
		Session: "FD-PM-beta",
		Project: "beta",
		Role:    "pm",
	})

	t.Run("no conflict", func(t *testing.T) {
		runner := &fakeFleetRunner{
			sessions: map[string][]RexSessionInfo{
				"local": {
					{SessionID: "s1", Label: "FD-Api"},
					{SessionID: "s2", Label: "FD-PM-beta"},
				},
			},
		}
		var warn bytes.Buffer
		err := CheckSinglePMGuardrail("alpha", false, FleetOptions{
			Runner:    runner,
			StateDir:  stateDir,
			BrainDir:  brainDir,
			ClaudeDir: claudeDir,
		}, &warn)
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		if warn.Len() != 0 {
			t.Fatalf("expected no warning, got %q", warn.String())
		}
	})

	t.Run("existing local PM refused even with force", func(t *testing.T) {
		localPMState := t.TempDir()
		if err := writeSessionMetaToDir(localPMState, SessionMeta{
			Session: "FD-PM-alpha",
			Project: "alpha",
			Role:    "pm",
		}); err != nil {
			t.Fatal(err)
		}
		runner := &fakeFleetRunner{
			sessions: map[string][]RexSessionInfo{
				"local": {{SessionID: "s1", Label: "FD-PM-alpha"}},
			},
		}
		for _, force := range []bool{false, true} {
			var warn bytes.Buffer
			err := CheckSinglePMGuardrail("alpha", force, FleetOptions{
				Runner:    runner,
				StateDir:  localPMState,
				BrainDir:  brainDir,
				ClaudeDir: claudeDir,
			}, &warn)
			if err == nil {
				t.Fatalf("force=%v: expected error for existing local PM, got nil", force)
			}
			if !strings.Contains(err.Error(), "FD-PM-alpha") || !strings.Contains(err.Error(), "local") {
				t.Fatalf("force=%v: error %q should name session and host", force, err.Error())
			}
		}
	})

	t.Run("existing remote PM refused even with force", func(t *testing.T) {
		runner := &fakeFleetRunner{
			hosts: []string{"mac-studio"},
			sessions: map[string][]RexSessionInfo{
				"local":      {},
				"mac-studio": {{SessionID: "r1", Label: "FD-PM-alpha"}},
			},
			remoteMeta: map[string]map[string]SessionMeta{
				"mac-studio": {
					"FD-PM-alpha": {
						Session: "FD-PM-alpha",
						Project: "alpha",
						Role:    "pm",
					},
				},
			},
		}
		for _, force := range []bool{false, true} {
			var warn bytes.Buffer
			err := CheckSinglePMGuardrail("alpha", force, FleetOptions{
				Runner:    runner,
				StateDir:  stateDir,
				BrainDir:  brainDir,
				ClaudeDir: claudeDir,
			}, &warn)
			if err == nil {
				t.Fatalf("force=%v: expected error for existing remote PM, got nil", force)
			}
			if !strings.Contains(err.Error(), "FD-PM-alpha") || !strings.Contains(err.Error(), "mac-studio") {
				t.Fatalf("force=%v: error %q should name session and host", force, err.Error())
			}
		}
	})

	t.Run("unreachable host fails safe without force", func(t *testing.T) {
		runner := &fakeFleetRunner{
			hosts: []string{"offline-box"},
			sessions: map[string][]RexSessionInfo{
				"local": {{SessionID: "s1", Label: "FD-Api"}},
			},
			sessionErr: map[string]error{
				"offline-box": errors.New("connection timed out"),
			},
		}
		var warn bytes.Buffer
		err := CheckSinglePMGuardrail("alpha", false, FleetOptions{
			Runner:    runner,
			StateDir:  stateDir,
			BrainDir:  brainDir,
			ClaudeDir: claudeDir,
		}, &warn)
		if err == nil {
			t.Fatal("expected error when host is unreachable and force=false")
		}
		if !strings.Contains(err.Error(), "--force") {
			t.Fatalf("error %q should mention --force", err.Error())
		}
		if !strings.Contains(warn.String(), "offline-box") {
			t.Fatalf("warning %q should list unreachable host", warn.String())
		}
	})

	t.Run("unreachable host warns and succeeds with force", func(t *testing.T) {
		runner := &fakeFleetRunner{
			hosts: []string{"offline-box"},
			sessions: map[string][]RexSessionInfo{
				"local": {{SessionID: "s1", Label: "FD-Api"}},
			},
			sessionErr: map[string]error{
				"offline-box": errors.New("connection timed out"),
			},
		}
		var warn bytes.Buffer
		err := CheckSinglePMGuardrail("alpha", true, FleetOptions{
			Runner:    runner,
			StateDir:  stateDir,
			BrainDir:  brainDir,
			ClaudeDir: claudeDir,
		}, &warn)
		if err != nil {
			t.Fatalf("expected nil with force=true, got %v", err)
		}
		if !strings.Contains(warn.String(), "offline-box") {
			t.Fatalf("warning %q should list unreachable host", warn.String())
		}
	})

	t.Run("existing PM still refused with force and unreachable host", func(t *testing.T) {
		localPMState := t.TempDir()
		if err := writeSessionMetaToDir(localPMState, SessionMeta{
			Session: "FD-PM-alpha",
			Project: "alpha",
			Role:    "pm",
		}); err != nil {
			t.Fatal(err)
		}
		runner := &fakeFleetRunner{
			hosts: []string{"offline-box"},
			sessions: map[string][]RexSessionInfo{
				"local": {{SessionID: "s1", Label: "FD-PM-alpha"}},
			},
			sessionErr: map[string]error{
				"offline-box": errors.New("connection timed out"),
			},
		}
		var warn bytes.Buffer
		err := CheckSinglePMGuardrail("alpha", true, FleetOptions{
			Runner:    runner,
			StateDir:  localPMState,
			BrainDir:  brainDir,
			ClaudeDir: claudeDir,
		}, &warn)
		if err == nil {
			t.Fatal("expected error for existing PM even with force=true")
		}
		if !strings.Contains(err.Error(), "FD-PM-alpha") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestBuildPMSessionCreateRequest(t *testing.T) {
	opts := UpOptions{
		Project: "alpha",
		PM:      true,
		Repos:   []string{"org/api", "org/web"},
		YOLO:    true,
	}

	t.Run("agy backend", func(t *testing.T) {
		req := BuildPMSessionCreateRequest(opts, "FD-PM-alpha", "/tmp/alpha", "/usr/local/bin/flightdeck", "Gemini 4 Neon (Medium)", "", BackendAgy)
		if req.Label != "FD-PM-alpha" {
			t.Fatalf("Label = %q, want FD-PM-alpha", req.Label)
		}
		root := req.InitialWindows[0].Layout.Split
		if root == nil || root.Direction != "horizontal" || root.Ratio != 0.45 {
			t.Fatalf("unexpected root split: %+v", root)
		}
		orch := root.Before.Block
		if orch == nil || orch.Label != "orchestrator" {
			t.Fatalf("unexpected left block: %+v", orch)
		}
		if orch.Options.Env["FLIGHTDECK_ROLE"] != "pm" || orch.Options.Env["FLIGHTDECK_PROJECT"] != "alpha" {
			t.Fatalf("unexpected orch env: %+v", orch.Options.Env)
		}
		if _, ok := orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"]; ok {
			t.Fatal("unexpected CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS on agy PM")
		}
		wantCmd := []string{"agy", "--model", "Gemini 4 Neon (Medium)", "--dangerously-skip-permissions"}
		if !slices.Equal(orch.Options.Command, wantCmd) {
			t.Fatalf("orch cmd = %v, want %v", orch.Options.Command, wantCmd)
		}

		right := root.After.Split
		if right == nil || right.Direction != "vertical" || right.Ratio != 0.55 {
			t.Fatalf("unexpected right split: %+v", right)
		}
		fleetBlk := right.Before.Block
		if fleetBlk == nil || fleetBlk.Label != "fleet" {
			t.Fatalf("unexpected top-right block: %+v", fleetBlk)
		}
		wantFleetCmd := []string{"/usr/local/bin/flightdeck", "fleet", "dash", "--project", "alpha"}
		if !slices.Equal(fleetBlk.Options.Command, wantFleetCmd) {
			t.Fatalf("fleet cmd = %v, want %v", fleetBlk.Options.Command, wantFleetCmd)
		}
		if fleetBlk.Options.Env["FLIGHTDECK_ROLE"] != "pm" || fleetBlk.Options.Env["FLIGHTDECK_PROJECT"] != "alpha" || fleetBlk.Options.Env["FLIGHTDECK_BACKEND"] != string(BackendAgy) {
			t.Fatalf("unexpected fleet env: %+v", fleetBlk.Options.Env)
		}

		bottomRight := right.After.Split
		if bottomRight == nil || bottomRight.Direction != "horizontal" || bottomRight.Ratio != 0.50 {
			t.Fatalf("unexpected bottom-right split: %+v", bottomRight)
		}

		prsBlk := bottomRight.Before.Block
		if prsBlk == nil || prsBlk.Label != "prs" {
			t.Fatalf("unexpected bottom-right left block: %+v", prsBlk)
		}
		wantPRsCmd := []string{"/usr/local/bin/flightdeck", "prs", "--project", "alpha", "--repo", "org/api", "--repo", "org/web"}
		if !slices.Equal(prsBlk.Options.Command, wantPRsCmd) {
			t.Fatalf("prs cmd = %v, want %v", prsBlk.Options.Command, wantPRsCmd)
		}
		if prsBlk.Options.Env["FLIGHTDECK_ROLE"] != "pm" || prsBlk.Options.Env["FLIGHTDECK_PROJECT"] != "alpha" || prsBlk.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("unexpected prs env: %+v", prsBlk.Options.Env)
		}

		issuesBlk := bottomRight.After.Block
		if issuesBlk == nil || issuesBlk.Label != "issues" {
			t.Fatalf("unexpected bottom-right right block: %+v", issuesBlk)
		}
		wantIssuesCmd := []string{"/usr/local/bin/flightdeck", "issues", "--project", "alpha", "--all-repos", "--repo", "org/api", "--repo", "org/web"}
		if !slices.Equal(issuesBlk.Options.Command, wantIssuesCmd) {
			t.Fatalf("issues cmd = %v, want %v", issuesBlk.Options.Command, wantIssuesCmd)
		}
		if issuesBlk.Options.Env["FLIGHTDECK_ROLE"] != "pm" || issuesBlk.Options.Env["FLIGHTDECK_PROJECT"] != "alpha" || issuesBlk.Options.Env["FLIGHTDECK_YOLO"] != "1" {
			t.Fatalf("unexpected issues env: %+v", issuesBlk.Options.Env)
		}
	})

	t.Run("claude backend zero Agent Teams", func(t *testing.T) {
		req := BuildPMSessionCreateRequest(opts, "FD-PM-alpha", "/tmp/alpha", "/usr/local/bin/flightdeck", "sonnet", "/home/user/.claude/flightdeck-pm.md", BackendClaude)
		orch := req.InitialWindows[0].Layout.Split.Before.Block
		if _, ok := orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"]; ok {
			t.Fatal("Claude PM must NOT set CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS")
		}
		for _, arg := range orch.Options.Command {
			if arg == "--teammate-mode" {
				t.Fatalf("Claude PM must NOT pass --teammate-mode: %v", orch.Options.Command)
			}
		}
		wantCmd := []string{
			"claude",
			"--model", "sonnet",
			"--disallowedTools", "Edit,Write,NotebookEdit",
			"--append-system-prompt-file", "/home/user/.claude/flightdeck-pm.md",
			"--dangerously-skip-permissions",
		}
		if !slices.Equal(orch.Options.Command, wantCmd) {
			t.Fatalf("claude PM cmd = %v, want %v", orch.Options.Command, wantCmd)
		}
		fleetBlk := req.InitialWindows[0].Layout.Split.After.Split.Before.Block
		if fleetBlk == nil || fleetBlk.Options.Env["FLIGHTDECK_BACKEND"] != string(BackendClaude) {
			t.Fatalf("unexpected claude fleet env: %+v", fleetBlk)
		}
	})
}

func TestEnsurePMRulesAndClaudePMRules(t *testing.T) {
	home := t.TempDir()

	agyPath, err := EnsurePMRules(home)
	if err != nil {
		t.Fatalf("EnsurePMRules: %v", err)
	}
	if agyPath != filepath.Join(home, ".gemini", "config", "rules", "flightdeck-pm.md") {
		t.Fatalf("unexpected agy rules path: %q", agyPath)
	}
	agyBytes, err := os.ReadFile(agyPath)
	if err != nil {
		t.Fatal(err)
	}
	agyText := string(agyBytes)
	for _, needle := range []string{
		"FLIGHTDECK_ROLE=pm",
		"NEVER",
		"cto",
		"/swarm",
		"flightdeck fleet status",
		"flightdeck fleet dash",
		"flightdeck fleet send",
		"GitHub Issues Roadmap & Backlog",
		"Per-Repo Issue Sovereignty",
		"bsq gh",
		"bsq gh issue ... -R <owner>/<repo>",
		"NEVER** store private-repo roadmap items",
		"Full issue-tracking autonomy (without asking)",
		"bsq gh issue",
		"bsq gh label",
		"repos/<owner>/<repo>/milestones",
		"without asking the human",
		"roadmap",
		"P0",
		"P1",
		"P2",
		"mod:<repo>",
		"ready",
		"dispatched",
		"blocked",
		"acceptance criteria",
		"flightdeck clip --set",
		"flightdeck fleet read --unread --mark-read",
		"flightdeck fleet board",
		"flightdeck fleet retro --project $FLIGHTDECK_PROJECT",
		"leader `b`",
		"zero-clobber",
		"Proactive Fleet Stewardship (Default)",
		"10–15 minute `schedule`",
		"zero idle spam",
		"flightdeck fleet send --direct",
		"FLIGHTDECK_YOLO=1",
		"unblocked dependency waves",
	} {
		if !strings.Contains(agyText, needle) {
			t.Errorf("flightdeck-pm.md missing %q", needle)
		}
	}
	for _, forbidden := range []string{"Master repo", "Master issue", "Master-repo"} {
		if strings.Contains(agyText, forbidden) {
			t.Errorf("flightdeck-pm.md must not contain %q", forbidden)
		}
	}

	claudePath, err := EnsureClaudePMRules(home)
	if err != nil {
		t.Fatalf("EnsureClaudePMRules: %v", err)
	}
	if claudePath != filepath.Join(home, ".claude", "flightdeck-pm.md") {
		t.Fatalf("unexpected claude rules path: %q", claudePath)
	}
	claudeBytes, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	claudeText := string(claudeBytes)
	for _, needle := range []string{
		"FLIGHTDECK_ROLE=pm",
		"NEVER",
		"cto",
		"flightdeck fleet status",
		"flightdeck fleet dash",
		"flightdeck fleet send",
		"GitHub Issues Roadmap & Backlog",
		"Per-Repo Issue Sovereignty",
		"gh issue ... -R <owner>/<repo>",
		"NEVER** store private-repo roadmap items",
		"Full issue-tracking autonomy (without asking)",
		"gh issue",
		"gh label",
		"repos/<owner>/<repo>/milestones",
		"without asking the human",
		"roadmap",
		"P0",
		"P1",
		"P2",
		"mod:<repo>",
		"ready",
		"dispatched",
		"blocked",
		"acceptance criteria",
		"flightdeck clip --set",
		"flightdeck fleet read --unread --mark-read",
		"flightdeck fleet board",
		"flightdeck fleet retro --project $FLIGHTDECK_PROJECT",
		"leader `b`",
		"zero-clobber",
		"Proactive Fleet Stewardship (Default)",
		"10–15 minute `schedule`",
		"zero idle spam",
		"flightdeck fleet send --direct",
		"FLIGHTDECK_YOLO=1",
		"unblocked dependency waves",
	} {
		if !strings.Contains(claudeText, needle) {
			t.Errorf("claude flightdeck-pm.md missing %q", needle)
		}
	}
	for _, forbidden := range []string{"Master repo", "Master issue", "Master-repo"} {
		if strings.Contains(claudeText, forbidden) {
			t.Errorf("claude flightdeck-pm.md must not contain %q", forbidden)
		}
	}
}

func TestRunSessionStartHook_PM(t *testing.T) {
	var out bytes.Buffer
	env := func(k string) string {
		switch k {
		case "FLIGHTDECK_ROLE":
			return "pm"
		case "FLIGHTDECK_SESSION":
			return "FD-PM-alpha"
		case "FLIGHTDECK_PROJECT":
			return "alpha"
		default:
			return ""
		}
	}
	RunHook("session-start", strings.NewReader("{}"), &out, "", env)

	var resp struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal hook output: %v (%s)", err, out.String())
	}
	if len(resp.InjectSteps) != 1 {
		t.Fatalf("expected 1 injectStep, got %d", len(resp.InjectSteps))
	}
	msg := resp.InjectSteps[0].SystemMessage.SystemMessage
	for _, needle := range []string{
		"FLIGHTDECK_ROLE=pm is ACTIVE (session: FD-PM-alpha, project: alpha)",
		"NEVER write or edit repository files",
		"NEVER spawn `cto`",
		"/swarm",
		"flightdeck fleet status",
		"flightdeck fleet dash",
		"flightdeck fleet send",
		"flightdeck fleet retro --project $FLIGHTDECK_PROJECT",
		"Per-Repo Issue Sovereignty",
		"HARD PRIVACY GUARDRAIL",
		"gh issue ... -R <owner>/<repo>",
		"gh issue",
		"roadmap",
		"dispatched",
		"10–15m `schedule` check-ins",
		"flightdeck fleet send --direct",
		"ask the human before dispatching the next Milestone/wave",
	} {
		if !strings.Contains(msg, needle) {
			t.Errorf("session-start PM message missing %q in %q", needle, msg)
		}
	}
	if strings.Contains(msg, "Master-repo") || strings.Contains(msg, "Master repo") || strings.Contains(msg, "Master issue") {
		t.Errorf("did not expect Master-repo/Master issue reference in PM session-start: %q", msg)
	}
	if strings.Contains(msg, "YOLO MODE ACTIVE") {
		t.Errorf("did not expect YOLO MODE ACTIVE in non-YOLO PM session-start: %q", msg)
	}

	// YOLO PM session-start hook enables auto-chaining of unblocked dependency waves.
	var outYOLO bytes.Buffer
	envYOLO := func(k string) string {
		if k == "FLIGHTDECK_YOLO" {
			return "1"
		}
		return env(k)
	}
	RunHook("session-start", strings.NewReader("{}"), &outYOLO, "", envYOLO)
	var respYOLO struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(outYOLO.Bytes(), &respYOLO); err != nil {
		t.Fatalf("unmarshal YOLO PM hook output: %v (%s)", err, outYOLO.String())
	}
	if len(respYOLO.InjectSteps) != 1 {
		t.Fatalf("expected 1 injectStep for YOLO PM, got %d", len(respYOLO.InjectSteps))
	}
	msgYOLO := respYOLO.InjectSteps[0].SystemMessage.SystemMessage
	for _, needle := range []string{
		"YOLO MODE ACTIVE (FLIGHTDECK_YOLO=1)",
		"10–15m `schedule` check-ins",
		"flightdeck fleet send --direct",
		"auto-chain unblocked dependency waves",
	} {
		if !strings.Contains(msgYOLO, needle) {
			t.Errorf("session-start YOLO PM message missing %q in %q", needle, msgYOLO)
		}
	}
}

func TestRunSessionStartHook_OrchestratorWithProject(t *testing.T) {
	runWithProject := func(project string) string {
		t.Helper()
		var out bytes.Buffer
		env := func(k string) string {
			switch k {
			case "FLIGHTDECK_ROLE":
				return "orchestrator"
			case "FLIGHTDECK_SESSION":
				return "FD-worker"
			case "FLIGHTDECK_PROJECT":
				return project
			default:
				return ""
			}
		}
		RunHook("session-start", strings.NewReader("{}"), &out, "", env)
		var resp struct {
			InjectSteps []struct {
				SystemMessage struct {
					SystemMessage string `json:"systemMessage"`
				} `json:"systemMessage"`
			} `json:"injectSteps"`
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal hook output: %v (%s)", err, out.String())
		}
		if len(resp.InjectSteps) != 1 {
			t.Fatalf("expected 1 injectStep, got %d", len(resp.InjectSteps))
		}
		return resp.InjectSteps[0].SystemMessage.SystemMessage
	}

	withProject := runWithProject("alpha")
	for _, needle := range []string{
		"session: FD-worker, project: alpha,",
		"BS-PM-alpha",
		"bsq fleet send --project alpha BS-PM-alpha",
		"[done]",
		"[blocked]",
		"[escalate]",
		"[status]",
		"never finish PM-dispatched tasks silently",
	} {
		if !strings.Contains(withProject, needle) {
			t.Errorf("orchestrator with project missing %q in %q", needle, withProject)
		}
	}

	withoutProject := runWithProject("")
	for _, unwanted := range []string{
		"project:",
		"BS-PM-",
		"FD-PM-",
		"bsq fleet send",
		"flightdeck fleet send",
	} {
		if strings.Contains(withoutProject, unwanted) {
			t.Errorf("orchestrator without project unexpectedly contained %q in %q", unwanted, withoutProject)
		}
	}
}

func TestDetectProjectRepos(t *testing.T) {
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	for _, m := range []SessionMeta{
		{Session: "FD-Api", Project: "alpha", Role: "orchestrator", Repos: []string{"org/api", "org/shared"}},
		{Session: "FD-Web", Project: "alpha", Role: "orchestrator", Repos: []string{"org/web", "org/shared"}},
		{Session: "FD-Other", Project: "beta", Role: "orchestrator", Repos: []string{"org/beta"}},
	} {
		if err := writeSessionMetaToDir(stateDir, m); err != nil {
			t.Fatal(err)
		}
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]RexSessionInfo{
			"local": {
				{SessionID: "s1", Label: "FD-Api"},
				{SessionID: "s2", Label: "FD-Web"},
				{SessionID: "s3", Label: "FD-Other"},
			},
		},
	}

	got := DetectProjectRepos("alpha", []string{"org/cli", "org/api"}, FleetOptions{
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	want := []string{"org/api", "org/cli", "org/shared", "org/web"}
	if !slices.Equal(got, want) {
		t.Fatalf("DetectProjectRepos = %v, want %v", got, want)
	}
}

func TestRunUp_PMRequiresProject(t *testing.T) {
	t.Setenv("BSQ_PROJECT", "")
	t.Setenv("FLIGHTDECK_PROJECT", "")

	tmpRoot := t.TempDir()
	workdir := filepath.Join(tmpRoot, "my-app")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}
	stateDir := t.TempDir()
	homeDir := t.TempDir()
	runner := &onboardFakeUpRunner{}
	var out bytes.Buffer

	if err := RunUp(UpOptions{
		PM:       true,
		Force:    true,
		Workdir:  workdir,
		StateDir: stateDir,
		HomeDir:  homeDir,
		Backend:  BackendAgy,
		Runner:   runner,
		LookPath: lookPathFor("rex", "agy"),
		Stdout:   &out,
		Getenv:   func(string) string { return "" },
	}); err != nil {
		t.Fatalf("RunUp default project derivation failed: %v", err)
	}

	metaMap := ReadSessionMetaDir(stateDir)
	meta, ok := metaMap["BS-PM-my-app"]
	if !ok {
		t.Fatalf("expected BS-PM-my-app metadata, got %v", metaMap)
	}
	if meta.Project != "my-app" || meta.Role != "pm" {
		t.Fatalf("unexpected SessionMeta: %+v", meta)
	}

	// Explicit invalid project name must still fail validation.
	err := RunUp(UpOptions{
		PM:       true,
		Project:  "../bad",
		Workdir:  workdir,
		StateDir: stateDir,
		HomeDir:  homeDir,
		Backend:  BackendAgy,
		Runner:   runner,
		LookPath: lookPathFor("rex", "agy"),
		Getenv:   func(string) string { return "" },
	})
	if err == nil {
		t.Fatal("expected error when explicit project name is invalid")
	}
	if !strings.Contains(err.Error(), "project") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCheckSinglePMGuardrail_RemotePMDetectedWhenMetaFails(t *testing.T) {
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()

	// Remote 3-pane PM has no "agents" block, only orchestrator + fleet + prs,
	// and FetchRemoteMeta fails (remoteMeta not populated).
	runner := &fakeFleetRunner{
		hosts: []string{"hobby-pi"},
		sessions: map[string][]RexSessionInfo{
			"local":    {},
			"hobby-pi": {{SessionID: "r1", Label: "FD-PM-alpha"}},
		},
		views: map[string]rexViewResponse{
			"hobby-pi/FD-PM-alpha": makeTestView("r1", map[string]string{
				"orchestrator": "blk:orch",
				"fleet":        "blk:fleet",
				"prs":          "blk:prs",
			}),
		},
		blockMethod: map[string][]byte{
			"hobby-pi/FD-PM-alpha/blk:fleet/program_resume_records": []byte(`{
				"records": [{
					"chosen": true,
					"cwd": "/home/pi/workspace",
					"command": ["/home/pi/.local/bin/flightdeck", "fleet", "dash", "--project", "alpha"],
					"env": {"FLIGHTDECK_ROLE": "pm", "FLIGHTDECK_PROJECT": "alpha"}
				}]
			}`),
		},
	}

	var warn bytes.Buffer
	err := CheckSinglePMGuardrail("alpha", false, FleetOptions{
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	}, &warn)
	if err == nil {
		t.Fatal("expected CheckSinglePMGuardrail to refuse duplicate remote PM even when FetchRemoteMeta fails")
	}
	if !strings.Contains(err.Error(), "FD-PM-alpha") || !strings.Contains(err.Error(), "hobby-pi") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBuildPMSessionCreateRequest_PreservesRoleAndProjectEnv(t *testing.T) {
	req := BuildPMSessionCreateRequest(UpOptions{
		Project: "alpha",
		Repos:   []string{"org/api"},
	}, "FD-PM-alpha", "/tmp/alpha", "/usr/local/bin/flightdeck", "gemini-4-neon-high", "/tmp/pm.md", BackendAgy)

	blocks := map[string]RexBlockSpec{}
	var walk func(n *RexLayoutNode)
	walk = func(n *RexLayoutNode) {
		if n == nil {
			return
		}
		if n.Block != nil {
			blocks[n.Block.Label] = *n.Block
		}
		if n.Split != nil {
			walk(n.Split.Before)
			walk(n.Split.After)
		}
	}
	walk(&req.InitialWindows[0].Layout)

	for _, name := range []string{"orchestrator", "fleet", "prs", "issues"} {
		blk, ok := blocks[name]
		if !ok {
			t.Fatalf("missing %q block in PM layout", name)
		}
		if blk.Options.Env["FLIGHTDECK_ROLE"] != "pm" {
			t.Errorf("block %q FLIGHTDECK_ROLE = %q, want pm", name, blk.Options.Env["FLIGHTDECK_ROLE"])
		}
		if blk.Options.Env["FLIGHTDECK_PROJECT"] != "alpha" {
			t.Errorf("block %q FLIGHTDECK_PROJECT = %q, want alpha", name, blk.Options.Env["FLIGHTDECK_PROJECT"])
		}
	}
}

func TestCheckMixedRepoVisibility(t *testing.T) {
	t.Run("mixed public and private triggers warning", func(t *testing.T) {
		report := CheckMixedRepoVisibility(context.Background(), []string{"org/public-oss", "org/private-infra", "org/public-oss"}, func(_ context.Context, repo string) (bool, error) {
			return repo == "org/private-infra", nil
		})
		if !report.Mixed {
			t.Fatalf("expected Mixed=true, got %+v", report)
		}
		warn := FormatMixedVisibilityWarning("alpha", report)
		for _, want := range []string{
			"PRIVACY GUARDRAIL",
			`project "alpha"`,
			"public=[org/public-oss]",
			"private=[org/private-infra]",
			"Per-Repo Issue Sovereignty",
		} {
			if !strings.Contains(warn, want) {
				t.Errorf("warning missing %q: %s", want, warn)
			}
		}
	})

	t.Run("all public does not warn", func(t *testing.T) {
		report := CheckMixedRepoVisibility(context.Background(), []string{"org/a", "org/b"}, func(context.Context, string) (bool, error) {
			return false, nil
		})
		if report.Mixed || FormatMixedVisibilityWarning("alpha", report) != "" {
			t.Fatalf("expected no mixed warning for all-public, got %+v", report)
		}
	})

	t.Run("all private does not warn", func(t *testing.T) {
		report := CheckMixedRepoVisibility(context.Background(), []string{"org/a", "org/b"}, func(context.Context, string) (bool, error) {
			return true, nil
		})
		if report.Mixed || FormatMixedVisibilityWarning("alpha", report) != "" {
			t.Fatalf("expected no mixed warning for all-private, got %+v", report)
		}
	})

	t.Run("offline errors degrade gracefully without warning", func(t *testing.T) {
		report := CheckMixedRepoVisibility(context.Background(), []string{"org/a", "org/b"}, func(context.Context, string) (bool, error) {
			return false, errors.New("gh: network unreachable")
		})
		if report.Mixed || len(report.UnknownRepos) != 2 || FormatMixedVisibilityWarning("alpha", report) != "" {
			t.Fatalf("expected graceful offline degradation, got %+v", report)
		}
	})
}

func TestPMMixedVisibilityHookWarning(t *testing.T) {
	env := func(string) string { return "" }

	mixedDeps := hookDeps{
		detectProjectRepos: func(string, []string, FleetOptions) []string {
			return []string{"org/public-oss", "org/private-core"}
		},
		repoVisibilityFetcher: func(_ context.Context, repo string) (bool, error) {
			return repo == "org/private-core", nil
		},
	}
	warn := pmMixedVisibilityHookWarning("alpha", env, mixedDeps)
	if !strings.Contains(warn, "PRIVACY GUARDRAIL") || !strings.Contains(warn, "org/private-core") {
		t.Fatalf("expected mixed visibility warning in PM hook, got %q", warn)
	}

	uniformDeps := hookDeps{
		detectProjectRepos: func(string, []string, FleetOptions) []string {
			return []string{"org/a", "org/b"}
		},
		repoVisibilityFetcher: func(context.Context, string) (bool, error) {
			return false, nil
		},
	}
	if got := pmMixedVisibilityHookWarning("alpha", env, uniformDeps); got != "" {
		t.Fatalf("expected empty warning for uniform visibility, got %q", got)
	}

	offlineDeps := hookDeps{
		detectProjectRepos: func(string, []string, FleetOptions) []string {
			return []string{"org/a", "org/b"}
		},
		repoVisibilityFetcher: func(context.Context, string) (bool, error) {
			return false, errors.New("offline")
		},
	}
	if got := pmMixedVisibilityHookWarning("alpha", env, offlineDeps); got != "" {
		t.Fatalf("expected empty warning when offline, got %q", got)
	}
}

func TestDefaultRepoVisibilityFetcher(t *testing.T) {
	binDir := t.TempDir()
	fakeGH := filepath.Join(binDir, "gh")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "repo" ] && [ "${2:-}" = "view" ]; then
  if [ "${3:-}" = "org/private-repo" ]; then
    printf '{"isPrivate":true}\n'
    exit 0
  fi
  printf '{"isPrivate":false}\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeGH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BSQ_GH_APP_ID", "")
	t.Setenv("BSQ_GH_APP_INSTALLATION_ID", "")
	t.Setenv("BSQ_GH_APP_PRIVATE_KEY_PATH", "")
	t.Setenv("BSQ_GH_APP_CONFIG_DIR", t.TempDir())
	t.Setenv("FLIGHTDECK_GH_APP_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	fetcher := DefaultRepoVisibilityFetcher(t.TempDir())
	priv, err := fetcher(context.Background(), "org/private-repo")
	if err != nil {
		t.Fatalf("private repo fetch error: %v", err)
	}
	if !priv {
		t.Fatalf("expected private=true, got false")
	}

	pub, err := fetcher(context.Background(), "org/public-repo")
	if err != nil {
		t.Fatalf("public repo fetch error: %v", err)
	}
	if pub {
		t.Fatalf("expected private=false, got true")
	}
}
