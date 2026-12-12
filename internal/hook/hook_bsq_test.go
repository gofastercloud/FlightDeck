package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func clearBSQIsolationEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"BSQ_PORT_BASE",
		"BSQ_PORT_STRIDE",
		"BSQ_PORT_SLOT",
		"BSQ_WORKTREE_SLOT",
		"BSQ_PORT_HTTP",
		"BSQ_PORT_MCP",
		"BSQ_PORT_METRICS",
		"BSQ_SCRATCH_DIR",
		"BSQ_RUN_ID",
		"BSQ_WORKTREE_ROOT",
	} {
		t.Setenv(k, "")
	}
}

func TestRunHookAndBlinkt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	type call struct {
		method string
		path   string
		body   map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, call{r.Method, r.URL.Path, body})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	// 1. Outside FlightDeck -> no Blinkt call, always prints {}
	var out bytes.Buffer
	RunHook("working", strings.NewReader("{}"), &out, filepath.Join(t.TempDir(), "no-tty"), func(k string) string {
		if k == "BLINKT_ADDR" {
			return srv.URL
		}
		return ""
	})
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {}, got %q", out.String())
	}
	if len(calls) != 0 {
		t.Fatalf("expected 0 Blinkt calls outside FlightDeck, got %d", len(calls))
	}

	// 2. Inside Orchestrator pane -> working, done, error, idle
	env := func(k string) string {
		switch k {
		case "BLINKT_ADDR":
			return srv.URL
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-FlightDeck"
		}
		return ""
	}
	ttyFile := filepath.Join(t.TempDir(), "tty")
	_ = os.WriteFile(ttyFile, nil, 0o644)

	for _, tc := range []struct {
		ev, payload string
	}{
		{"working", `{}`},
		{"stop", `{"terminationReason":"model_stop"}`},
		{"stop", `{"error":"rate limit"}`},
		{"stop", `{"terminationReason":"USER_CANCELED"}`},
	} {
		out.Reset()
		RunHook(tc.ev, strings.NewReader(tc.payload), &out, ttyFile, env)
		if strings.TrimSpace(out.String()) != "{}" {
			t.Fatalf("expected {}, got %q", out.String())
		}
	}

	if len(calls) != 4 {
		t.Fatalf("expected 4 Blinkt calls, got %d: %+v", len(calls), calls)
	}
	if calls[0].body["mode"] != "pulse" || calls[0].body["color"] != "blue" {
		t.Errorf("unexpected working lease: %+v", calls[0])
	}
	if calls[1].body["mode"] != "flash" || calls[1].body["color"] != "red" || calls[1].body["priority"] != float64(50) {
		t.Errorf("unexpected done lease: %+v", calls[1])
	}
	if calls[2].body["mode"] != "flash" || calls[2].body["priority"] != float64(60) {
		t.Errorf("unexpected error lease: %+v", calls[2])
	}
	if calls[3].method != http.MethodDelete || calls[3].path != "/v1/lease/bsq-FD-FlightDeck-orchestrator" {
		t.Errorf("unexpected idle clear: %+v", calls[3])
	}

	ttyBytes, _ := os.ReadFile(ttyFile)
	if !strings.Contains(string(ttyBytes), "\033]7501;state=working:app=agy\033\\") {
		t.Errorf("missing OSC 7501 working sequence in %q", string(ttyBytes))
	}
}

func TestRunHookGuard(t *testing.T) {
	var out bytes.Buffer
	env := func(k string) string {
		if k == "BSQ_ROLE" {
			return "orchestrator"
		}
		return ""
	}
	RunHook("guard", strings.NewReader(`{"conversationId":"any","toolCall":{"name":"edit_file","args":{"Path":"/repo/main.go"}}}`), &out, "", env)
	if !strings.Contains(out.String(), `"decision":"deny"`) {
		t.Fatalf("expected CoS repo write to be denied, got %q", out.String())
	}

	out.Reset()
	RunHook("guard", strings.NewReader(`{"conversationId":"any","artifactDirectoryPath":"/tmp/artifacts","toolCall":{"name":"edit_file","args":{"Path":"/tmp/artifacts/plan.md"}}}`), &out, "", env)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected CoS artifact write to be allowed, got %q", out.String())
	}
}

func TestRunHookSessionStart(t *testing.T) {
	clearBSQIsolationEnv(t)
	workdir := t.TempDir()

	// Outside BorderSquirrel -> {}
	var out bytes.Buffer
	runHookWithDeps("session-start", strings.NewReader(`{}`), &out, "", func(string) string { return "" }, hookDeps{workdir: workdir})
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected empty JSON outside BorderSquirrel, got %q", out.String())
	}

	// Remains hermetic even if cwd has .env.bsq and process env has BSQ_PORT_BASE/BSQ_SCRATCH_DIR
	dirtyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirtyDir, ".env.bsq"), []byte("BSQ_PORT_BASE=20170\nBSQ_SCRATCH_DIR=/tmp/scratch\n"), 0o600); err != nil {
		t.Fatalf("write .env.bsq: %v", err)
	}
	t.Chdir(dirtyDir)
	t.Setenv("BSQ_PORT_BASE", "20170")
	t.Setenv("BSQ_SCRATCH_DIR", "/tmp/scratch")
	out.Reset()
	runHookWithDeps("session-start", strings.NewReader(`{}`), &out, "", func(string) string { return "" }, hookDeps{workdir: workdir})
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected empty JSON with isolated workdir despite .env.bsq in cwd, got %q", out.String())
	}

	// Inside BorderSquirrel orchestrator -> injects CoS systemMessage
	out.Reset()
	runHookWithDeps("session-start", strings.NewReader(`{}`), &out, "", func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-BlazeSSL"
		case "BSQ_CTO_MODEL":
			return "gemini-4-neon-high"
		}
		return ""
	}, hookDeps{workdir: workdir})
	if !strings.Contains(out.String(), `"injectSteps"`) || !strings.Contains(out.String(), `BSQ_ROLE=orchestrator is ACTIVE`) || !strings.Contains(out.String(), `FD-BlazeSSL`) {
		t.Fatalf("expected SessionStart injectSteps with CoS identity, got %q", out.String())
	}
}

func TestRunHookSessionStartMergePolicy(t *testing.T) {
	clearBSQIsolationEnv(t)
	workdir := t.TempDir()
	cases := []struct {
		policy string
		want   string
	}{
		{policy: "", want: "Merge policy: auto"},
		{policy: "ci-green", want: "gh pr checks"},
		{policy: "human-approval", want: "@coordinator"},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		runHookWithDeps("session-start", strings.NewReader(`{}`), &out, "", func(k string) string {
			switch k {
			case "BSQ_ROLE":
				return "orchestrator"
			case "BSQ_SESSION":
				return "FD-Test"
			case "BSQ_MERGE_POLICY":
				return tc.policy
			}
			return ""
		}, hookDeps{workdir: workdir})
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("policy=%q: expected %q in SessionStart output, got %q", tc.policy, tc.want, out.String())
		}
	}
}

func TestRunHookIgnoresIdlePrompt(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	env := func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-Test"
		case "BLINKT_ADDR":
			return srv.URL
		}
		return ""
	}

	cases := []struct {
		event   string
		payload string
	}{
		{event: "idle_prompt", payload: `{}`},
		{event: "Notification", payload: `{"notification_type":"idle_prompt"}`},
		{event: "Notification", payload: `{"notificationType":"idle_prompt"}`},
	}

	for _, tc := range cases {
		ttyFile := filepath.Join(t.TempDir(), "tty")
		_ = os.WriteFile(ttyFile, nil, 0o644)
		var out bytes.Buffer
		RunHook(tc.event, strings.NewReader(tc.payload), &out, ttyFile, env)
		if strings.TrimSpace(out.String()) != "{}" {
			t.Fatalf("event=%q payload=%q: out = %q, want {}", tc.event, tc.payload, out.String())
		}
		if ttyBytes, _ := os.ReadFile(ttyFile); len(ttyBytes) != 0 {
			t.Fatalf("event=%q payload=%q: expected 0 OSC 7501 bytes, got %q", tc.event, tc.payload, string(ttyBytes))
		}
	}
	if calls != 0 {
		t.Fatalf("expected 0 Blinkt! calls for idle_prompt, got %d", calls)
	}
}

func TestRunHookNativeOSC7501SkipsTTY(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ttyFile := filepath.Join(t.TempDir(), "tty")
	_ = os.WriteFile(ttyFile, nil, 0o644)

	var out bytes.Buffer
	RunHook("working", strings.NewReader(`{}`), &out, ttyFile, func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-Test"
		case "BLINKT_ADDR":
			return srv.URL
		case "BSQ_NATIVE_OSC7501":
			return "1"
		}
		return ""
	})

	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("out = %q, want {}", out.String())
	}
	if ttyBytes, _ := os.ReadFile(ttyFile); len(ttyBytes) != 0 {
		t.Fatalf("expected 0 OSC 7501 bytes when BSQ_NATIVE_OSC7501=1, got %q", string(ttyBytes))
	}
	if calls != 1 {
		t.Fatalf("expected 1 Blinkt! call, got %d", calls)
	}
}

func TestRunHookSessionStartYOLO(t *testing.T) {
	clearBSQIsolationEnv(t)
	workdir := t.TempDir()
	var outYOLO bytes.Buffer
	runHookWithDeps("session-start", strings.NewReader(`{}`), &outYOLO, "", func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-YOLO"
		case "BSQ_YOLO":
			return "1"
		}
		return ""
	}, hookDeps{workdir: workdir})
	gotYOLO := outYOLO.String()
	for _, want := range []string{
		"Merge policy: yolo — YOLO MODE ACTIVE (BSQ_YOLO=1)",
		"zero escalations",
		"Approved by CTO",
		"git push --force",
		"git reset --hard",
		"NEVER edit repository files",
		"Pass this YOLO directive verbatim",
	} {
		if !strings.Contains(gotYOLO, want) {
			t.Errorf("session-start YOLO hook missing %q in:\n%s", want, gotYOLO)
		}
	}
	if strings.Contains(gotYOLO, "escalating breaking") {
		t.Errorf("session-start YOLO hook must not include non-YOLO escalation guidance:\n%s", gotYOLO)
	}

	var outNormal bytes.Buffer
	runHookWithDeps("session-start", strings.NewReader(`{}`), &outNormal, "", func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_SESSION":
			return "FD-Normal"
		}
		return ""
	}, hookDeps{workdir: workdir})
	if strings.Contains(outNormal.String(), "YOLO MODE ACTIVE") {
		t.Fatalf("did not expect YOLO directive when BSQ_YOLO is unset:\n%s", outNormal.String())
	}
}

func TestRunHookFleetBoardDelivery(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)

	// Append messages: one for FD-Core, one for FD-Web, one broadcast.
	if _, err := bsq.AppendFleetMessage("Alpha", "FD-PM-Alpha", "FD-Core", "start PR 1"); err != nil {
		t.Fatalf("AppendFleetMessage #1: %v", err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "FD-PM-Alpha", "FD-Web", "not for core"); err != nil {
		t.Fatalf("AppendFleetMessage #2: %v", err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "FD-PM-Alpha", "@all", "sync meeting"); err != nil {
		t.Fatalf("AppendFleetMessage #3: %v", err)
	}

	envCore := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "FD-Core"
		case "BSQ_ROLE":
			return "orchestrator"
		case "BSQ_NATIVE_OSC7501":
			return "1"
		}
		return ""
	}

	// First working hook delivers #1 and #3 without advancing the Fleet Board read cursor.
	var out1 bytes.Buffer
	RunHook("working", strings.NewReader(`{}`), &out1, filepath.Join(t.TempDir(), "no-tty"), envCore)
	var resp1 struct {
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out1.Bytes()), &resp1); err != nil {
		t.Fatalf("unmarshal working hook output %q: %v", out1.String(), err)
	}
	if !strings.Contains(resp1.SystemMessage, "[BorderSquirrel Fleet Board — Alpha unread messages]") ||
		!strings.Contains(resp1.SystemMessage, "#1 FD-PM-Alpha -> FD-Core: start PR 1") ||
		!strings.Contains(resp1.SystemMessage, "#3 FD-PM-Alpha -> @all: sync meeting") ||
		strings.Contains(resp1.SystemMessage, "not for core") {
		t.Fatalf("unexpected working hook systemMessage:\n%s", resp1.SystemMessage)
	}

	// Second working hook does not re-inject already-delivered messages -> emits {}.
	var out2 bytes.Buffer
	RunHook("working", strings.NewReader(`{}`), &out2, filepath.Join(t.TempDir(), "no-tty"), envCore)
	if strings.TrimSpace(out2.String()) != "{}" {
		t.Fatalf("expected {} on second working hook, got %q", out2.String())
	}

	// Fleet Board read cursor is still unread until explicit --unread --mark-read.
	coreUnread, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-Core", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages FD-Core: %v", err)
	}
	if len(coreUnread) != 2 {
		t.Fatalf("expected 2 unread FD-Core messages after working hook, got %d", len(coreUnread))
	}
	coreAfterMark, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-Core", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages FD-Core after mark: %v", err)
	}
	if len(coreAfterMark) != 0 {
		t.Fatalf("expected 0 unread FD-Core messages after mark-read, got %d", len(coreAfterMark))
	}

	// Session-start for PM receives unread messages addressed to FD-PM-Alpha or @all.
	if _, err := bsq.AppendFleetMessage("Alpha", "FD-Core", "FD-PM-Alpha", "[done] PR #42 merged"); err != nil {
		t.Fatalf("AppendFleetMessage #4: %v", err)
	}
	envPM := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "Alpha"
		case "BSQ_SESSION":
			return "FD-PM-Alpha"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	}
	var outPM bytes.Buffer
	runHookWithDeps("session-start", strings.NewReader(`{}`), &outPM, "", envPM, hookDeps{workdir: t.TempDir()})
	var pmResp struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(outPM.Bytes()), &pmResp); err != nil {
		t.Fatalf("unmarshal PM session-start output %q: %v", outPM.String(), err)
	}
	if len(pmResp.InjectSteps) == 0 {
		t.Fatalf("expected injectSteps in PM session-start output: %s", outPM.String())
	}
	gotPM := pmResp.InjectSteps[0].SystemMessage.SystemMessage
	if !strings.Contains(gotPM, "[BorderSquirrel Fleet Board — Alpha unread messages]") ||
		!strings.Contains(gotPM, "#4 FD-Core -> FD-PM-Alpha: [done] PR #42 merged") {
		t.Fatalf("expected unread Fleet Board message in PM session-start output:\n%s", gotPM)
	}
	// Session-start hook must NOT advance the Fleet Board read cursor for PM (#3 @all and #4).
	unreadPM, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-PM-Alpha", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages PM: %v", err)
	}
	if len(unreadPM) != 2 || unreadPM[0].Seq != 3 || unreadPM[1].Seq != 4 {
		t.Fatalf("expected #3 and #4 unread for PM after session-start, got %+v", unreadPM)
	}
	unreadPMAfter, err := bsq.ReadUnreadFleetMessages("Alpha", "FD-PM-Alpha", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages PM after mark: %v", err)
	}
	if len(unreadPMAfter) != 0 {
		t.Fatalf("expected 0 unread PM messages after mark-read, got %d", len(unreadPMAfter))
	}
}

func TestRunHookOSC7501BackendApp(t *testing.T) {
	ttyFile := filepath.Join(t.TempDir(), "tty")
	_ = os.WriteFile(ttyFile, nil, 0o644)

	var out bytes.Buffer
	RunHook("working", strings.NewReader(`{}`), &out, ttyFile, func(k string) string {
		if k == "BSQ_BACKEND" {
			return "claude"
		}
		return ""
	})
	ttyBytes, _ := os.ReadFile(ttyFile)
	if !strings.Contains(string(ttyBytes), "\033]7501;state=working:app=claude\033\\") {
		t.Fatalf("expected app=claude in OSC 7501 output, got %q", string(ttyBytes))
	}
}

func TestRunSessionStartHook_PM(t *testing.T) {
	var out bytes.Buffer
	env := func(k string) string {
		switch k {
		case "BSQ_ROLE":
			return "pm"
		case "BSQ_SESSION":
			return "BS-PM-alpha"
		case "BSQ_PROJECT":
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
		"BSQ_ROLE=pm is ACTIVE (session: BS-PM-alpha, project: alpha)",
		"NEVER write or edit repository files",
		"NEVER spawn `cto`",
		"/swarm",
		"bsq fleet status",
		"bsq fleet dash",
		"bsq fleet send",
		"bsq fleet retro --project $BSQ_PROJECT",
		"Per-Repo Issue Sovereignty",
		"HARD PRIVACY GUARDRAIL",
		"gh issue ... -R <owner>/<repo>",
		"gh issue",
		"roadmap",
		"dispatched",
		"Event-driven auto-wake + mechanical safety-net sweep",
		"do NOT start a 10–15m `schedule` polling loop",
		"bsq fleet send --direct",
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
		if k == "BSQ_YOLO" {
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
		"YOLO MODE ACTIVE (BSQ_YOLO=1)",
		"Event-driven auto-wake + mechanical safety-net sweep",
		"do NOT start a 10–15m `schedule` polling loop",
		"bsq fleet send --direct",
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
			case "BSQ_ROLE":
				return "orchestrator"
			case "BSQ_SESSION":
				return "BS-worker"
			case "BSQ_PROJECT":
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
		"session: BS-worker, project: alpha,",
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
		"BS-PM-",
		"bsq fleet send",
		"bsq fleet send",
	} {
		if strings.Contains(withoutProject, unwanted) {
			t.Errorf("orchestrator without project unexpectedly contained %q in %q", unwanted, withoutProject)
		}
	}
}

func TestPMMixedVisibilityHookWarning(t *testing.T) {
	env := func(string) string { return "" }

	mixedDeps := hookDeps{
		detectProjectRepos: func(string, []string, fleet.FleetOptions) []string {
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
		detectProjectRepos: func(string, []string, fleet.FleetOptions) []string {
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
		detectProjectRepos: func(string, []string, fleet.FleetOptions) []string {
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
