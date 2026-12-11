package bsq

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func TestBuildSessionCreateRequestAgy(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	t.Setenv("BSQ_YOLO", "")
	t.Setenv("FLIGHTDECK_YOLO", "")
	t.Setenv("BSQ_PROJECT", "")
	t.Setenv("FLIGHTDECK_PROJECT", "")
	opts := UpOptions{
		Repos:      []string{"owner/repo1", "owner/repo2"},
		TestCmd:    "go test -race ./...",
		BlinktAddr: "http://127.0.0.1:8080",
	}

	req := BuildSessionCreateRequest(
		opts,
		"FD-FlightDeck",
		"/tmp/work/FlightDeck",
		"/usr/local/bin/flightdeck",
		"Gemini 4 Neon (Medium)",
		"gemini-4-neon-high",
		"gemini-4-hydrogen-medium",
		"",
		BackendAgy,
		MergePolicyCIGreen,
	)

	if req.Label != "FD-FlightDeck" {
		t.Fatalf("expected session label FD-FlightDeck, got %q", req.Label)
	}
	if len(req.InitialWindows) != 1 {
		t.Fatalf("expected 1 initial window, got %d", len(req.InitialWindows))
	}
	win := req.InitialWindows[0]
	if win.WindowLabel != "FD-FlightDeck" {
		t.Fatalf("expected window_label FD-FlightDeck, got %q", win.WindowLabel)
	}

	// Outer split: 45/55 horizontal (orchestrator | right column).
	outer := win.Layout.Split
	if outer == nil || outer.Direction != "horizontal" || outer.Ratio != 0.45 {
		t.Fatalf("unexpected outer split: %+v", outer)
	}
	orch := outer.Before.Block
	if orch == nil || orch.Label != "orchestrator" || orch.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected orchestrator block: %+v", orch)
	}
	if orch.Options.Cwd != "/tmp/work/FlightDeck" {
		t.Fatalf("unexpected orchestrator cwd: %q", orch.Options.Cwd)
	}
	wantOrchCmd := []string{"agy", "--model", "Gemini 4 Neon (Medium)"}
	if !reflect.DeepEqual(orch.Options.Command, wantOrchCmd) {
		t.Fatalf("unexpected orchestrator command: got %v, want %v", orch.Options.Command, wantOrchCmd)
	}
	wantOrchEnv := map[string]string{
		"FLIGHTDECK_BACKEND":      "agy",
		"FLIGHTDECK_SESSION":      "FD-FlightDeck",
		"FLIGHTDECK_ROLE":         "orchestrator",
		"FLIGHTDECK_MERGE_POLICY": "ci-green",
		"FLIGHTDECK_COS_MODEL":    "Gemini 4 Neon (Medium)",
		"FLIGHTDECK_CTO_MODEL":    "gemini-4-neon-high",
		"FLIGHTDECK_WORKER_MODEL": "gemini-4-hydrogen-medium",
		"BLINKT_ADDR":             "http://127.0.0.1:8080",
	}
	if !reflect.DeepEqual(orch.Options.Env, wantOrchEnv) {
		t.Fatalf("unexpected orchestrator env:\ngot:  %v\nwant: %v", orch.Options.Env, wantOrchEnv)
	}

	// Right split: 50/50 vertical (agents | lower-right).
	right := outer.After.Split
	if right == nil || right.Direction != "vertical" || right.Ratio != 0.5 {
		t.Fatalf("unexpected right split: %+v", right)
	}
	agents := right.Before.Block
	if agents == nil || agents.Label != "agents" || agents.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected agents block: %+v", agents)
	}
	wantAgentsCmd := []string{
		"/usr/local/bin/flightdeck", "dash",
		"--session", "FD-FlightDeck",
		"--backend", "agy",
		"--since-now",
		"--blinkt",
		"--blinkt-addr", "http://127.0.0.1:8080",
	}
	if !reflect.DeepEqual(agents.Options.Command, wantAgentsCmd) {
		t.Fatalf("unexpected agents command: got %v, want %v", agents.Options.Command, wantAgentsCmd)
	}

	// Lower-right split: 50/50 vertical (prs | tests).
	lower := right.After.Split
	if lower == nil || lower.Direction != "vertical" || lower.Ratio != 0.5 {
		t.Fatalf("unexpected lower-right split: %+v", lower)
	}
	prs := lower.Before.Block
	if prs == nil || prs.Label != "prs" || prs.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected prs block: %+v", prs)
	}
	wantPRsCmd := []string{"/usr/local/bin/flightdeck", "prs", "--repo", "owner/repo1", "--repo", "owner/repo2"}
	if !reflect.DeepEqual(prs.Options.Command, wantPRsCmd) {
		t.Fatalf("unexpected prs command: got %v, want %v", prs.Options.Command, wantPRsCmd)
	}

	tests := lower.After.Block
	if tests == nil || tests.Label != "tests" || tests.Flavor != rexTerminalFlavor {
		t.Fatalf("unexpected tests block: %+v", tests)
	}
	wantTestsCmd := []string{"/usr/local/bin/flightdeck", "tests", "--workdir", "/tmp/work/FlightDeck", "--cmd", "go test -race ./..."}
	if !reflect.DeepEqual(tests.Options.Command, wantTestsCmd) {
		t.Fatalf("unexpected tests command: got %v, want %v", tests.Options.Command, wantTestsCmd)
	}
	wantTestsEnv := map[string]string{"FLIGHTDECK_TEST_CMD": "go test -race ./..."}
	if !reflect.DeepEqual(tests.Options.Env, wantTestsEnv) {
		t.Fatalf("unexpected tests env: got %v, want %v", tests.Options.Env, wantTestsEnv)
	}

	// Verify JSON round-trip produces valid JSON with expected keys.
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded["label"] != "FD-FlightDeck" {
		t.Fatalf("expected JSON label FD-FlightDeck, got %v", decoded["label"])
	}
}

func TestBuildSessionCreateRequestClaudeDefaults(t *testing.T) {
	req := BuildSessionCreateRequest(
		UpOptions{},
		"FD-Demo",
		"/tmp/work/Demo",
		"flightdeck",
		"sonnet",
		"opus",
		"sonnet",
		"/home/dave/.claude/flightdeck-cos.md",
		BackendClaude,
		"",
	)

	outer := req.InitialWindows[0].Layout.Split
	orch := outer.Before.Block
	if orch.Options.Env["FLIGHTDECK_BACKEND"] != "claude" {
		t.Fatalf("expected claude backend env, got %q", orch.Options.Env["FLIGHTDECK_BACKEND"])
	}
	if orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] != "1" {
		t.Fatalf("expected CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1, got %q", orch.Options.Env["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"])
	}
	if orch.Options.Env["FLIGHTDECK_MERGE_POLICY"] != "auto" {
		t.Fatalf("expected default merge policy auto, got %q", orch.Options.Env["FLIGHTDECK_MERGE_POLICY"])
	}
	if _, hasBlinkt := orch.Options.Env["BLINKT_ADDR"]; hasBlinkt {
		t.Fatalf("did not expect BLINKT_ADDR when BlinktAddr is empty")
	}
	wantCmd := BuildClaudeLaunchArgs("sonnet", "/home/dave/.claude/flightdeck-cos.md")
	if !reflect.DeepEqual(orch.Options.Command, wantCmd) {
		t.Fatalf("unexpected claude command: got %v, want %v", orch.Options.Command, wantCmd)
	}

	agents := outer.After.Split.Before.Block
	wantAgents := []string{"flightdeck", "dash", "--session", "FD-Demo", "--backend", "claude", "--since-now", "--blinkt"}
	if !reflect.DeepEqual(agents.Options.Command, wantAgents) {
		t.Fatalf("unexpected agents command: got %v, want %v", agents.Options.Command, wantAgents)
	}

	tests := outer.After.Split.After.Split.After.Block
	if len(tests.Options.Env) != 0 {
		t.Fatalf("expected empty tests env when TestCmd is unset, got %v", tests.Options.Env)
	}
}

func TestResolveYOLOEnv(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{" yes ", true},
		{"On", true},
		{"0", false},
		{"false", false},
		{"off", false},
		{"", false},
	}
	for _, tc := range cases {
		got := ResolveYOLOEnv(func(k string) string {
			if k == "FLIGHTDECK_YOLO" {
				return tc.val
			}
			return ""
		})
		if got != tc.want {
			t.Errorf("ResolveYOLOEnv(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestValidateMergePolicyYOLO(t *testing.T) {
	if err := ValidateMergePolicyYOLO(MergePolicyCIGreen, false); err != nil {
		t.Fatalf("expected nil when yolo=false, got %v", err)
	}
	if err := ValidateMergePolicyYOLO(MergePolicyAuto, true); err != nil {
		t.Fatalf("expected nil for auto with yolo=true, got %v", err)
	}
	if err := ValidateMergePolicyYOLO("", true); err != nil {
		t.Fatalf("expected nil for empty policy with yolo=true, got %v", err)
	}
	for _, policy := range []MergePolicy{MergePolicyCIGreen, MergePolicyHumanApproval} {
		if err := ValidateMergePolicyYOLO(policy, true); err == nil {
			t.Fatalf("expected error for policy %q with yolo=true", policy)
		}
	}
}

func TestRunUpYOLOMergePolicyConflictFailsFast(t *testing.T) {
	for _, policy := range []MergePolicy{MergePolicyCIGreen, MergePolicyHumanApproval} {
		err := RunUp(UpOptions{
			Backend:     BackendAgy,
			MergePolicy: policy,
			YOLO:        true,
			Workdir:     t.TempDir(),
		})
		if err == nil {
			t.Fatalf("expected RunUp to fail fast for YOLO + %q", policy)
		}
		if !strings.Contains(err.Error(), "cannot combine --yolo") {
			t.Fatalf("unexpected error for YOLO + %q: %v", policy, err)
		}
	}
}

func TestBuildSessionCreateRequestYOLO(t *testing.T) {
	for _, backend := range []Backend{BackendAgy, BackendClaude} {
		req := BuildSessionCreateRequest(
			UpOptions{YOLO: true},
			"FD-Demo",
			"/tmp/work/Demo",
			"flightdeck",
			"cos-model",
			"cto-model",
			"worker-model",
			"/home/dave/.claude/flightdeck-cos.md",
			backend,
			MergePolicyAuto,
		)
		outer := req.InitialWindows[0].Layout.Split
		orch := outer.Before.Block
		if orch.Options.Env["FLIGHTDECK_YOLO"] != "1" || orch.Options.Env["BSQ_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 and BSQ_YOLO=1 in orchEnv, got %v", backend, orch.Options.Env)
		}
		if !containsArg(orch.Options.Command, "--dangerously-skip-permissions") {
			t.Fatalf("%s: expected --dangerously-skip-permissions in orchCmd %v", backend, orch.Options.Command)
		}
		if backend == BackendClaude && !containsArgPair(orch.Options.Command, "--disallowedTools", "Edit,Write,NotebookEdit") {
			t.Fatalf("claude: expected --disallowedTools Edit,Write,NotebookEdit preserved in %v", orch.Options.Command)
		}

		agents := outer.After.Split.Before.Block
		if !containsArg(agents.Options.Command, "--yolo") {
			t.Fatalf("%s: expected --yolo in agentsCmd %v", backend, agents.Options.Command)
		}
		if agents.Options.Env["FLIGHTDECK_YOLO"] != "1" || agents.Options.Env["BSQ_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 and BSQ_YOLO=1 in agents Env, got %v", backend, agents.Options.Env)
		}

		prs := outer.After.Split.After.Split.Before.Block
		if prs.Options.Env["FLIGHTDECK_YOLO"] != "1" || prs.Options.Env["BSQ_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 and BSQ_YOLO=1 in prs Env, got %v", backend, prs.Options.Env)
		}

		tests := outer.After.Split.After.Split.After.Block
		if tests.Options.Env["FLIGHTDECK_YOLO"] != "1" || tests.Options.Env["BSQ_YOLO"] != "1" {
			t.Fatalf("%s: expected FLIGHTDECK_YOLO=1 and BSQ_YOLO=1 in tests Env, got %v", backend, tests.Options.Env)
		}
	}
}

func TestEnsureCosRulesYOLO(t *testing.T) {
	home := t.TempDir()
	p, err := EnsureCosRules(home)
	if err != nil {
		t.Fatalf("EnsureCosRules: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read cos rules: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"## YOLO Mode (`FLIGHTDECK_YOLO=1`)",
		"Zero escalations",
		"Approved by CTO",
		"git push --force",
		"git reset --hard",
		"Prefix-matchable commands",
		"Pass verbatim",
		"bsq clip --set",
		"bsq verify-and-land",
		"BSQ_COS_WARN_CTX",
		"bsq fleet read --unread --mark-read",
		"bsq fleet board",
		"leader `b`",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("cos rules missing %q", want)
		}
	}
}

func TestBuildSessionCreateRequestProjectAndRole(t *testing.T) {
	opts := UpOptions{
		Project: "FlightDeck",
		Role:    "pm",
	}
	req := BuildSessionCreateRequest(
		opts,
		"FD-FlightDeck",
		"/tmp/work/FlightDeck",
		"/usr/local/bin/flightdeck",
		"Gemini 4 Neon (Medium)",
		"gemini-4-neon-high",
		"gemini-4-hydrogen-medium",
		"",
		BackendAgy,
		MergePolicyAuto,
	)

	outer := req.InitialWindows[0].Layout.Split
	orch := outer.Before.Block
	if got := orch.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("orchestrator FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	if got := orch.Options.Env["FLIGHTDECK_ROLE"]; got != "pm" {
		t.Fatalf("orchestrator FLIGHTDECK_ROLE = %q, want pm", got)
	}

	right := outer.After.Split
	agents := right.Before.Block
	if got := agents.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("agents FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	if !containsArgPair(agents.Options.Command, "--project", "FlightDeck") {
		t.Fatalf("agents command missing --project FlightDeck: %v", agents.Options.Command)
	}

	lower := right.After.Split
	prs := lower.Before.Block
	if got := prs.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("prs FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
	tests := lower.After.Block
	if got := tests.Options.Env["FLIGHTDECK_PROJECT"]; got != "FlightDeck" {
		t.Fatalf("tests FLIGHTDECK_PROJECT = %q, want FlightDeck", got)
	}
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func containsArgPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

func TestResolveUpSessionEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "orchestrator ignores FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_ROLE":    "orchestrator",
				"FLIGHTDECK_SESSION": "FD-FlightDeck",
			},
			want: "",
		},
		{
			name: "pm ignores FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_ROLE":    "pm",
				"FLIGHTDECK_SESSION": "FD-PM-FlightDeck",
			},
			want: "",
		},
		{
			name: "unset role inherits FLIGHTDECK_SESSION",
			env: map[string]string{
				"FLIGHTDECK_SESSION": "FD-Custom",
			},
			want: "FD-Custom",
		},
		{
			name: "unset role falls back to BUILDER_SESSION",
			env: map[string]string{
				"BUILDER_SESSION": "FD-Legacy",
			},
			want: "FD-Legacy",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveUpSessionEnv(func(k string) string {
				return tc.env[k]
			})
			if got != tc.want {
				t.Fatalf("ResolveUpSessionEnv() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildSessionCreateRequestPortLeaseAndMaxParallel(t *testing.T) {
	lease := PortLease{
		Slot:     2,
		BasePort: 20020,
		Stride:   10,
		Session:  "FD-Demo",
	}
	req := BuildSessionCreateRequest(
		UpOptions{
			MaxParallelBuilders: 4,
			RunID:               "run-123",
			PortLease:           &lease,
			ScratchRoot:         "/tmp/fd-scratch",
		},
		"FD-Demo",
		"/tmp/work/Demo",
		"/usr/local/bin/flightdeck",
		"cos-model",
		"cto-model",
		"worker-model",
		"",
		BackendAgy,
		MergePolicyAuto,
	)

	outer := req.InitialWindows[0].Layout.Split
	orch := outer.Before.Block
	tests := outer.After.Split.After.Split.After.Block

	if got := orch.Options.Env["FLIGHTDECK_MAX_PARALLEL_BUILDERS"]; got != "4" {
		t.Fatalf("orch FLIGHTDECK_MAX_PARALLEL_BUILDERS = %q, want 4", got)
	}
	if got := orch.Options.Env["FLIGHTDECK_RUN_ID"]; got != "run-123" {
		t.Fatalf("orch FLIGHTDECK_RUN_ID = %q, want run-123", got)
	}
	for k, want := range map[string]string{
		"FLIGHTDECK_WORKTREE_SLOT": "2",
		"FLIGHTDECK_PORT_BASE":     "20020",
		"FLIGHTDECK_PORT_HTTP":     "20020",
		"FLIGHTDECK_PORT_MCP":      "20021",
		"FLIGHTDECK_PORT_METRICS":  "20022",
		"FLIGHTDECK_SCRATCH_DIR":   "/tmp/fd-scratch/FD-Demo/2",
	} {
		if got := orch.Options.Env[k]; got != want {
			t.Errorf("orch env[%s] = %q, want %q", k, got, want)
		}
		if got := tests.Options.Env[k]; got != want {
			t.Errorf("tests env[%s] = %q, want %q", k, got, want)
		}
	}
}

func TestReconcileStartup(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	workdir := t.TempDir()
	stateDir := t.TempDir()
	scratchRoot := t.TempDir()

	// Initialise a real git repo so EnsureGitInfoExclude is exercised.
	if out, err := exec.Command("git", "init", workdir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}

	// Pre-populate ledger with an active wave, expected pane, worktree, and enqueued PR.
	ledgerDir := filepath.Join(workdir, ".flightdeck")
	store, _, err := ledger.Open(ledger.Options{Dir: ledgerDir})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	wavePayload, _ := json.Marshal(map[string]any{"wave": "w1", "panes": []string{"orchestrator", "agents"}})
	if _, err := store.Append(ledger.Envelope{Type: ledger.EventWaveDispatched, Session: "FD-Test", Payload: wavePayload}); err != nil {
		t.Fatal(err)
	}
	wtPayload, _ := json.Marshal(map[string]any{"path": "/missing/wt", "branch": "feat/x"})
	if _, err := store.Append(ledger.Envelope{Type: ledger.EventWorktreeCreated, Session: "FD-Test", Payload: wtPayload}); err != nil {
		t.Fatal(err)
	}
	mqPayload, _ := json.Marshal(map[string]any{"pr": 42})
	if _, err := store.Append(ledger.Envelope{Type: ledger.EventMQEnqueued, Session: "FD-Test", Payload: mqPayload}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	// Seed stale lease (missing worktree) and protected-PGID lease (must not be reaped).
	stalePath := filepath.Join(stateDir, portLeasesFileName)
	seedLeases := []PortLease{
		{Slot: 0, BasePort: 25000, Stride: 10, Session: "FD-Old", WorktreePath: "/nonexistent/wt", PID: 99999, PGID: 0},
		{Slot: 1, BasePort: 25010, Stride: 10, Session: "FD-Keep", WorktreePath: workdir, PID: 1234, PGID: 7777},
	}
	rawLeases, _ := json.Marshal(seedLeases)
	if err := os.WriteFile(stalePath, rawLeases, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := ReconcileStartup(StartupReconcileOptions{
		Session:        "FD-Test",
		Workdir:        workdir,
		StateDir:       stateDir,
		ScratchRoot:    scratchRoot,
		ProtectedPGIDs: []int{7777},
		ListRexPanes: func(string) ([]string, error) {
			return []string{"orchestrator"}, nil // "agents" missing
		},
		ListWorktrees: func(string) ([]string, error) {
			return []string{workdir}, nil // "/missing/wt" missing, workdir orphan
		},
		ListOpenPRs: func(string, time.Duration) ([]int, error) {
			return []int{}, nil // PR 42 no longer open -> out-of-band merged
		},
		PortOptions: &PortLeaseOptions{
			RangeStart: 25000,
			Stride:     10,
			MaxSlots:   10,
			ProbePort:  func(int) error { return nil },
			PGIDAlive:  func(pgid int) bool { return pgid == 7777 },
		},
	})
	if err != nil {
		t.Fatalf("ReconcileStartup: %v", err)
	}

	if !res.Report.HasActiveWave {
		t.Errorf("expected HasActiveWave=true")
	}
	if !reflect.DeepEqual(res.Report.MissingPanes, []string{"agents"}) {
		t.Errorf("MissingPanes = %v, want [agents]", res.Report.MissingPanes)
	}
	if !reflect.DeepEqual(res.Report.MissingWorktrees, []string{"/missing/wt"}) {
		t.Errorf("MissingWorktrees = %v, want [/missing/wt]", res.Report.MissingWorktrees)
	}
	if !reflect.DeepEqual(res.Report.OutOfBandMergedPRs, []int{42}) {
		t.Errorf("OutOfBandMergedPRs = %v, want [42]", res.Report.OutOfBandMergedPRs)
	}
	if !reflect.DeepEqual(res.ReapedSlots, []int{0}) {
		t.Errorf("ReapedSlots = %v, want [0] (slot 1 protected)", res.ReapedSlots)
	}
	if !res.LeaseOK || res.Lease.Slot != 0 {
		t.Fatalf("expected fresh lease on reaped slot 0, got %+v (ok=%v)", res.Lease, res.LeaseOK)
	}
	if res.EnvFilePath == "" {
		t.Fatalf("expected .env.flightdeck to be written")
	}
	envData, err := os.ReadFile(res.EnvFilePath)
	if err != nil {
		t.Fatalf("read .env.flightdeck: %v", err)
	}
	if !strings.Contains(string(envData), "export FLIGHTDECK_PORT_BASE='25000'") {
		t.Errorf("unexpected .env.flightdeck content:\n%s", string(envData))
	}

	// Offline gh pr list must skip cleanly without false out-of-band merges.
	resOffline, err := ReconcileStartup(StartupReconcileOptions{
		Session:     "FD-Test",
		Workdir:     workdir,
		StateDir:    stateDir,
		ScratchRoot: scratchRoot,
		ListRexPanes: func(string) ([]string, error) {
			return []string{"orchestrator", "agents"}, nil
		},
		ListWorktrees: func(string) ([]string, error) {
			return []string{workdir}, nil
		},
		ListOpenPRs: func(string, time.Duration) ([]int, error) {
			return nil, errors.New("network unreachable")
		},
		PortOptions: &PortLeaseOptions{
			RangeStart: 25000,
			Stride:     10,
			MaxSlots:   10,
			ProbePort:  func(int) error { return nil },
			PGIDAlive:  func(int) bool { return true },
		},
	})
	if err != nil {
		t.Fatalf("ReconcileStartup offline: %v", err)
	}
	if len(resOffline.Report.OutOfBandMergedPRs) != 0 {
		t.Errorf("offline gh check should not report out-of-band merged PRs, got %v", resOffline.Report.OutOfBandMergedPRs)
	}
}

func TestRunInstallBackendAgyHooksAndAbsPath(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	if err := RunInstallBackend("", BackendAgy); err != nil {
		t.Fatalf("RunInstallBackend: %v", err)
	}

	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatalf("read hooks.json: %v", err)
	}
	var parsed map[string]map[string][]struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	group := parsed["rex-osc7501"]
	wantTimeouts := map[string]int{
		"SessionStart":  10,
		"PreInvocation": 10,
		"PreToolUse":    5,
		"Stop":          10,
	}
	for ev, wantTO := range wantTimeouts {
		entries := group[ev]
		if len(entries) != 1 {
			t.Fatalf("%s: expected 1 entry, got %d", ev, len(entries))
		}
		if entries[0].Timeout != wantTO {
			t.Errorf("%s: timeout = %d, want %d", ev, entries[0].Timeout, wantTO)
		}
		bin := extractCommandBinary(entries[0].Command)
		if !filepath.IsAbs(bin) {
			t.Errorf("%s: command binary %q is not absolute", ev, bin)
		}
	}
}
