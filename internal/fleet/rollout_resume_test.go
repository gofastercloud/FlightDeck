package fleet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestBuildRolloutResumeCapsule_BoundedAndComplete(t *testing.T) {
	t.Parallel()

	capIdle := BuildRolloutResumeCapsule(RolloutResumeCapsuleOptions{
		Host:          "local",
		Project:       "proj-idle",
		PreviousMode:  "pm",
		PMMode:        true,
		TargetSession: "BS-PM-proj-idle",
	})
	if capIdle.HasActiveWork {
		t.Fatalf("expected HasActiveWork=false for idle project, got true")
	}
	if capIdle.Content != "" {
		t.Fatalf("expected empty content for idle project, got %q", capIdle.Content)
	}

	capActive := BuildRolloutResumeCapsule(RolloutResumeCapsuleOptions{
		Host:             "local",
		Project:          "proj-alpha",
		Milestone:        "v1.4.0",
		PreviousMode:     "pm",
		PMMode:           true,
		TargetSession:    "BS-PM-proj-alpha",
		Sessions:         []string{"BS-PM-proj-alpha", "BS-Core"},
		Workspace:        "/srv/alpha",
		Repos:            []string{"org/core"},
		DispatchedIssues: []string{"org/core#42: Implement cache [v1.4.0]"},
		UnreadMessages:   []string{"#9 BS-Core -> BS-PM-proj-alpha: [done] PR #101 ready"},
		WIPSummary:       "Active wave: wave-3",
	})
	if !capActive.HasActiveWork {
		t.Fatal("expected HasActiveWork=true")
	}
	if capActive.ByteLen > DefaultRolloutResumeMaxBytes {
		t.Fatalf("capsule ByteLen=%d exceeds cap %d", capActive.ByteLen, DefaultRolloutResumeMaxBytes)
	}
	for _, want := range []string{
		"proj-alpha",
		"Mode: pm",
		"Active Milestone: v1.4.0",
		"org/core#42: Implement cache",
		"#9 BS-Core -> BS-PM-proj-alpha: [done] PR #101 ready",
		"Active wave: wave-3",
	} {
		if !strings.Contains(capActive.Content, want) {
			t.Errorf("capsule missing %q:\n%s", want, capActive.Content)
		}
	}
}

func TestBuildRolloutResumeCapsule_TruncatesUTF8UnderCap(t *testing.T) {
	t.Parallel()

	huge := strings.Repeat("🚀", 2000)
	capOut := BuildRolloutResumeCapsule(RolloutResumeCapsuleOptions{
		Host:          "local",
		Project:       "proj-big",
		PreviousMode:  "standalone",
		TargetSession: "BS-Big",
		WIPSummary:    huge,
		MaxBytes:      512,
	})
	if !capOut.HasActiveWork || !capOut.Truncated {
		t.Fatalf("expected HasActiveWork=true and Truncated=true, got %+v", capOut)
	}
	if capOut.ByteLen > 512 {
		t.Fatalf("expected ByteLen <= 512, got %d", capOut.ByteLen)
	}
	if !utf8.ValidString(capOut.Content) {
		t.Fatal("truncated capsule is not valid UTF-8")
	}
	if !strings.HasSuffix(capOut.Content, rolloutTruncateMarker) {
		t.Fatalf("expected truncation marker suffix, got %q", capOut.Content)
	}
}

func TestWaitForPromptReady_WaitsThroughBootAndTimeout(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	probes := 0
	deps := FleetRolloutDeps{
		Now: func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		},
		ProbePromptReady: func(host, project, targetSession string) (bool, string, error) {
			probes++
			switch probes {
			case 1:
				return false, "session_not_found", nil
			case 2:
				return false, "active_turn_spinner", nil
			default:
				return true, "empty_prompt", nil
			}
		},
	}

	if err := waitForPromptReady(context.Background(), deps, "local", "proj-alpha", "BS-PM-proj-alpha", 10*time.Second, 2*time.Second); err != nil {
		t.Fatalf("waitForPromptReady failed: %v", err)
	}
	if probes != 3 {
		t.Fatalf("expected 3 probes, got %d", probes)
	}

	timeoutNow := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	timeoutDeps := FleetRolloutDeps{
		Now: func() time.Time { return timeoutNow },
		Sleep: func(_ context.Context, d time.Duration) error {
			timeoutNow = timeoutNow.Add(d)
			return nil
		},
		ProbePromptReady: func(host, project, targetSession string) (bool, string, error) {
			return false, "active_turn_indicator", nil
		},
	}
	err := waitForPromptReady(context.Background(), timeoutDeps, "local", "proj-alpha", "BS-PM-proj-alpha", 4*time.Second, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "active_turn_indicator") {
		t.Fatalf("expected timeout error with active_turn_indicator, got %v", err)
	}
}

func TestProbePromptReadyWithRunner_NeverClobbersActiveTurn(t *testing.T) {
	t.Parallel()

	captures := []string{
		"⠋ Thinking...",
		"Working on task (esc to interrupt)\n> ",
		"BorderSquirrel ready\n❯ ",
	}
	idx := 0
	runner := &mockPromptFleetRunner{
		sessions: []bsq.RexSessionInfo{{Label: "BS-PM-proj-alpha"}},
		capture: func() (string, error) {
			out := captures[idx]
			if idx < len(captures)-1 {
				idx++
			}
			return out, nil
		},
	}

	ready, reason, err := probePromptReadyWithRunner(runner, "local", "proj-alpha", "BS-PM-proj-alpha")
	if err != nil || ready || reason != "active_turn_spinner" {
		t.Fatalf("probe 1 = (%v, %q, %v), want (false, active_turn_spinner, nil)", ready, reason, err)
	}

	ready, reason, err = probePromptReadyWithRunner(runner, "local", "proj-alpha", "BS-PM-proj-alpha")
	if err != nil || ready || reason != "active_turn_indicator" {
		t.Fatalf("probe 2 = (%v, %q, %v), want (false, active_turn_indicator, nil)", ready, reason, err)
	}

	ready, reason, err = probePromptReadyWithRunner(runner, "local", "proj-alpha", "BS-PM-proj-alpha")
	if err != nil || !ready || reason != "empty_prompt" {
		t.Fatalf("probe 3 = (%v, %q, %v), want (true, empty_prompt, nil)", ready, reason, err)
	}
}

func TestDetectProjectPMMode_FromSessionAndProjectEnv(t *testing.T) {
	t.Parallel()

	pm, mode := detectProjectPMMode(FleetRolloutDeps{}, "local", "alpha", []FleetSession{
		{Session: "BS-PM-alpha", Role: "pm"},
	})
	if !pm || mode != "pm" {
		t.Fatalf("from session: got (%v, %q), want (true, pm)", pm, mode)
	}

	pm, mode = detectProjectPMMode(FleetRolloutDeps{
		HasProjectEnv: func(host, project string) bool { return project == "beta" },
	}, "local", "beta", []FleetSession{
		{Session: "BS-Beta-Repo", Role: "orchestrator"},
	})
	if !pm || mode != "pm" {
		t.Fatalf("from project env: got (%v, %q), want (true, pm)", pm, mode)
	}

	pm, mode = detectProjectPMMode(FleetRolloutDeps{
		HasProjectEnv: func(host, project string) bool { return false },
	}, "local", "gamma", []FleetSession{
		{Session: "BS-Gamma", Role: "orchestrator"},
	})
	if pm || mode != "standalone" {
		t.Fatalf("standalone: got (%v, %q), want (false, standalone)", pm, mode)
	}
}

func TestRemoteRolloutPMModeAndResumeHelpers_NoFdRPC(t *testing.T) {
	t.Parallel()

	var cmds []string
	runner := &mockRexRunner{}
	runner.handler = func(_ context.Context, args []string) ([]byte, error) {
		if slices.Contains(args, "_fd_rpc") {
			t.Fatalf("must never use _fd_rpc, got %v", args)
		}
		switch {
		case slices.Contains(args, "ls"):
			return []byte(`{"sessions":[{"session_id":"s1","label":"BS-PM-alpha"}]}`), nil
		case slices.Contains(args, "run"):
			script := args[len(args)-1]
			if strings.HasPrefix(script, "rm -f /tmp/bsq-rpc-") {
				return nil, nil
			}
			cmds = append(cmds, script)
			return []byte("blk_1\n"), nil
		case slices.Contains(args, "cp"):
			dst := args[len(args)-1]
			var payload []byte
			if len(cmds) > 0 && strings.Contains(cmds[len(cmds)-1], "fleet read") {
				payload = []byte(`[{"seq":5,"from":"BS-Core","to":"BS-PM-alpha","text":"[done] PR #12"}]`)
			} else if len(cmds) > 0 && strings.Contains(cmds[len(cmds)-1], "gh issue list") {
				payload = []byte(`[{"number":77,"title":"Ship feature","milestone":{"title":"v1.4"}} ]`)
			}
			return nil, os.WriteFile(dst, payload, 0o600)
		default:
			return nil, fmt.Errorf("unexpected rex args: %v", args)
		}
	}

	client := NewRexRemoteClient(RexRemoteOptions{
		Runner: runner,
		IDGen:  func() string { return "r299" },
		Sleep:  func(context.Context, time.Duration) error { return nil },
	})
	ctx := context.Background()

	if err := upProjectWithClientMode(ctx, client, "remote-host", "alpha", "/srv/alpha", nil, true); err != nil {
		t.Fatalf("upProjectWithClientMode(pm=true): %v", err)
	}
	if err := upProjectWithClientMode(ctx, client, "remote-host", "beta", "/srv/beta", nil, false); err != nil {
		t.Fatalf("upProjectWithClientMode(pm=false): %v", err)
	}
	if !hasProjectEnvWithClient(ctx, client, "remote-host", "alpha") {
		t.Fatal("expected hasProjectEnvWithClient=true")
	}
	msgs, err := readUnreadBoardWithClient(ctx, client, "remote-host", "alpha", "BS-PM-alpha")
	if err != nil || len(msgs) != 1 || msgs[0].Seq != 5 {
		t.Fatalf("readUnreadBoardWithClient = (%+v, %v)", msgs, err)
	}
	issues, ms, err := listDispatchedIssuesWithClient(ctx, client, "remote-host", "/srv/alpha", []string{"org/repo"})
	if err != nil || len(issues) != 1 || ms != "v1.4" {
		t.Fatalf("listDispatchedIssuesWithClient = (%v, %q, %v)", issues, ms, err)
	}

	if !strings.Contains(cmds[0], "bsq up --project 'alpha' --pm") {
		t.Errorf("pm up cmd = %q", cmds[0])
	}
	if !strings.Contains(cmds[1], "bsq up --project 'beta' --standalone") {
		t.Errorf("standalone up cmd = %q", cmds[1])
	}
	wantEnvCheck := `test -f "${XDG_CONFIG_HOME:-$HOME/.config}/bsq/projects/"'alpha'.env`
	if !strings.Contains(cmds[2], wantEnvCheck) {
		t.Errorf("check-project-env cmd = %q, want substring %q", cmds[2], wantEnvCheck)
	}
	wantBoardRead := `BSQ_SESSION='BS-PM-alpha' bsq fleet read --project 'alpha' --unread --json`
	if !strings.Contains(cmds[3], wantBoardRead) {
		t.Errorf("read-unread-board cmd = %q, want substring %q", cmds[3], wantBoardRead)
	}
}

func TestInjectResumeWithRunner_FallsBackToPMSession(t *testing.T) {
	t.Parallel()

	runner := &mockPromptFleetRunner{
		sessions: []bsq.RexSessionInfo{{Label: "BS-PM-alpha"}},
	}
	if err := injectResumeWithRunner(runner, "local", "alpha", "BS-Alpha", "resume capsule"); err != nil {
		t.Fatalf("injectResumeWithRunner error = %v", err)
	}
	if len(runner.sentSessions) != 1 || runner.sentSessions[0] != "BS-PM-alpha" {
		t.Fatalf("expected injection to BS-PM-alpha, got %v", runner.sentSessions)
	}
	if len(runner.sent) != 1 || runner.sent[0] != "resume capsule" {
		t.Fatalf("expected resume capsule sent, got %v", runner.sent)
	}
}

func TestDefaultHasProjectEnv_LocalTempXDG(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	envPath := filepath.Join(tmp, "bsq", "projects", "alpha.env")
	if err := os.MkdirAll(filepath.Dir(envPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("BSQ_TEAM_ALPHA=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !defaultHasProjectEnv("local", "alpha") {
		t.Fatal("expected defaultHasProjectEnv=true when project env exists")
	}
	if defaultHasProjectEnv("local", "missing") {
		t.Fatal("expected defaultHasProjectEnv=false when project env missing")
	}
}

type mockPromptFleetRunner struct {
	sessions     []bsq.RexSessionInfo
	capture      func() (string, error)
	sent         []string
	sentSessions []string
}

func (m *mockPromptFleetRunner) ListHosts() ([]string, error) { return nil, nil }
func (m *mockPromptFleetRunner) ListSessions(string) ([]bsq.RexSessionInfo, error) {
	return m.sessions, nil
}
func (m *mockPromptFleetRunner) SessionView(string, string) (bsq.RexViewResponse, error) {
	return bsq.RexViewResponse{}, nil
}
func (m *mockPromptFleetRunner) BlockMethod(string, string, string, string) ([]byte, error) {
	return nil, nil
}
func (m *mockPromptFleetRunner) CapturePane(string, string, string) (string, error) {
	return m.capture()
}
func (m *mockPromptFleetRunner) FetchRemoteMeta(string) (map[string]bsq.SessionMeta, error) {
	return nil, nil
}
func (m *mockPromptFleetRunner) SendToBlock(_ string, session string, _ string, msg string) error {
	m.sentSessions = append(m.sentSessions, session)
	m.sent = append(m.sent, msg)
	return nil
}
