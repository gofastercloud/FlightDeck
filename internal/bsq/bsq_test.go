package bsq

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

func generateTestRSAKeyPair(t *testing.T) (*rsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pkcs1 := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8 key: %v", err)
	}
	pkcs8 := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8Bytes,
	})
	return key, pkcs1, pkcs8
}

func TestDeriveSessionName(t *testing.T) {
	if got := DeriveSessionName("", "/home/pi/Code/FlightDeck", []string{"gofastercloud/FlightDeck"}); got != "BS-FlightDeck" {
		t.Fatalf("got %q, want BS-FlightDeck", got)
	}
	if got := DeriveSessionName("custom-fd", "/tmp/foo", nil); got != "custom-fd" {
		t.Fatalf("got %q, want custom-fd", got)
	}
	if got := DeriveSessionName("", "/tmp/my-app", nil); got != "BS-my-app" {
		t.Fatalf("got %q, want BS-my-app", got)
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

func TestRenderPRBoard(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	out := RenderPRBoard([]RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel",
			PRs: []gh.PRItem{
				{
					Number:      7,
					Title:       "Go-native dashboard",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/7",
					HeadRefName: "feat/go-dash",
					UpdatedAt:   now.Add(-5 * time.Minute),
				},
			},
		},
		{Repo: "gofastercloud/empty"},
	}, now)

	for _, want := range []string{"OPEN PULL REQUESTS (1)", "press r to refresh", "#7", "Go-native dashboard", "No open pull requests."} {
		if !strings.Contains(out, want) {
			t.Errorf("PR board missing %q:\n%s", want, out)
		}
	}
}

func TestRenderPRBoardRecentlyMerged(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	out := RenderPRBoard([]RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel",
			PRs: []gh.PRItem{
				{
					Number:      11,
					Title:       "Active feature",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/11",
					HeadRefName: "feat/active",
					State:       "OPEN",
					UpdatedAt:   now.Add(-2 * time.Minute),
				},
				{
					Number:      10,
					Title:       "CTO merged feature",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/10",
					HeadRefName: "feat/cto-merged",
					State:       "MERGED",
					MergedAt:    now.Add(-2 * time.Minute),
					Comments:    []gh.PRTextEntry{{Body: "Approved by CTO"}},
				},
				{
					Number:      9,
					Title:       "Owner merged hotfix",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/9",
					HeadRefName: "fix/owner",
					State:       "MERGED",
					MergedAt:    now.Add(-4 * time.Minute),
				},
				{
					Number:      8,
					Title:       "Expired merged PR",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/8",
					HeadRefName: "feat/old",
					State:       "MERGED",
					MergedAt:    now.Add(-6 * time.Minute),
				},
			},
		},
		{
			Repo: "gofastercloud/expired-only",
			PRs: []gh.PRItem{
				{
					Number:      3,
					Title:       "Old merged PR",
					URL:         "https://github.com/gofastercloud/expired-only/pull/3",
					HeadRefName: "feat/expired",
					State:       "MERGED",
					MergedAt:    now.Add(-10 * time.Minute),
				},
			},
		},
	}, now)

	for _, want := range []string{
		"OPEN PULL REQUESTS (1)",
		"#11", "Active feature",
		"#10", "CTO merged feature", "MERGED", "Approved by CTO",
		"#9", "Owner merged hotfix", "Approved by Owner",
		"No open pull requests.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("PR board missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"#8", "Expired merged PR", "#3", "Old merged PR"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("PR board should hide expired merged PR %q:\n%s", unwanted, out)
		}
	}
}

func TestMergeApprovalLabel(t *testing.T) {
	cases := []struct {
		name string
		pr   gh.PRItem
		want string
	}{
		{
			name: "comment marker",
			pr:   gh.PRItem{Comments: []gh.PRTextEntry{{Body: "LGTM — Approved by CTO"}}},
			want: "Approved by CTO",
		},
		{
			name: "review marker",
			pr:   gh.PRItem{Reviews: []gh.PRTextEntry{{Body: "approved by cto", State: "APPROVED"}}},
			want: "Approved by CTO",
		},
		{
			name: "body marker case-insensitive",
			pr:   gh.PRItem{Body: "Merged by CTO after checks passed."},
			want: "Approved by CTO",
		},
		{
			name: "owner fallback",
			pr:   gh.PRItem{Body: "Merged manually", Comments: []gh.PRTextEntry{{Body: "Looks good"}}},
			want: "Approved by Owner",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MergeApprovalLabel(tc.pr); got != tc.want {
				t.Fatalf("MergeApprovalLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDetectTestCommand(t *testing.T) {
	dir := t.TempDir()
	if got := DetectTestCommand(dir, "custom test"); got != "custom test" {
		t.Fatalf("override failed: %q", got)
	}

	// Lowest priority: go.mod
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "go test -timeout 2m ./..." {
		t.Fatalf("go.mod detection failed: %q", got)
	}

	// Makefile beats go.mod
	_ = os.WriteFile(filepath.Join(dir, "Makefile"), []byte("test:\n\tgo test ./...\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "make test" {
		t.Fatalf("Makefile detection failed: %q", got)
	}

	// scripts/test.sh beats Makefile
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "scripts", "test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if got := DetectTestCommand(dir, ""); got != "./scripts/test.sh" {
		t.Fatalf("scripts/test.sh detection failed: %q", got)
	}

	// .bsq.env beats scripts/test.sh
	_ = os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte("# comment\nexport BSQ_TEST_CMD=\"./scripts/dotbsq.sh\"\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "./scripts/dotbsq.sh" {
		t.Fatalf(".bsq.env detection failed: %q", got)
	}

	// bsq.env beats .bsq.env
	_ = os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_TEST_CMD=\"./scripts/bsq.sh\"\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "./scripts/bsq.sh" {
		t.Fatalf("bsq.env detection failed: %q", got)
	}
}

func TestRepoFingerprintGreenfield(t *testing.T) {
	dir := t.TempDir()
	fp0 := RepoFingerprint(dir)
	if fp0 != "" {
		t.Fatalf("expected empty fingerprint for empty dir, got %q", fp0)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n"), 0o644)
	fp1 := RepoFingerprint(dir)
	if fp1 == "" {
		t.Fatalf("expected non-empty fingerprint after creating go.mod")
	}
	_ = os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte("BSQ_TEST_CMD=true\n"), 0o644)
	fp2 := RepoFingerprint(dir)
	if fp2 == "" || fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after adding .bsq.env: fp1=%q fp2=%q", fp1, fp2)
	}
	_ = os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_TEST_CMD=true\n"), 0o644)
	fp3 := RepoFingerprint(dir)
	if fp3 == "" || fp3 == fp2 {
		t.Fatalf("expected fingerprint to change after adding bsq.env: fp2=%q fp3=%q", fp2, fp3)
	}
}

func TestRunTestBoardTimeout(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	code := RunTestBoard(dir, "sleep 5", time.Second, 150*time.Millisecond, true, &out)
	if code != 124 {
		t.Fatalf("expected exit code 124 on timeout, got %d", code)
	}
	if !strings.Contains(out.String(), "▲ TIMEOUT") {
		t.Fatalf("expected amber TIMEOUT badge in output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "timed out after") {
		t.Fatalf("expected timeout notice in output:\n%s", out.String())
	}
}

func TestRunPRBoardDynamicDetect(t *testing.T) {
	var out bytes.Buffer
	detected := false
	detect := func() []string {
		detected = true
		return []string{"gofastercloud/qaudit"}
	}
	fetcher := func(repo string) ([]gh.PRItem, error) {
		return []gh.PRItem{{Number: 1, Title: "Initial PR", HeadRefName: "main"}}, nil
	}
	RunPRBoard(nil, detect, time.Second, true, &out, fetcher)
	if !detected {
		t.Fatalf("expected detect callback to be invoked when repos is empty")
	}
	if !strings.Contains(out.String(), "gofastercloud/qaudit") || !strings.Contains(out.String(), "Initial PR") {
		t.Fatalf("expected dynamically detected repo PR in output:\n%s", out.String())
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

func TestEnsureCosRules(t *testing.T) {
	home := t.TempDir()
	path, err := EnsureCosRules(home)
	if err != nil {
		t.Fatalf("EnsureCosRules failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing bsq-cos.md: %v", err)
	}
	content := string(data)
	for _, want := range []string{
		"Hard Boundary: No Hands on Keyboard",
		`"cto"`,
		"swarm kill cto",
		"cto-2",
		"qa-builder",
		"<~500",
		"one focused PR",
		"exact owned files",
		"interface signatures",
		"exact verification command",
		"explicit exclusions",
		".github/workflows",
		"go vet ./... && go test -race -count=1 ./...",
		"Approved by CTO",
		"BSQ_MERGE_POLICY",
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
		"## Project PM Reporting (`BSQ_PROJECT`)",
		"BS-PM-$BSQ_PROJECT",
		"bsq fleet send --project $BSQ_PROJECT BS-PM-$BSQ_PROJECT",
		"[blocked]",
		"Never finish a PM-dispatched task silently",
		".githooks/pre-push",
		"Lean-CTO & Adversarial Reviewer (Critic)",
		"architecture, worker recruitment/briefing, and final approval/merge ONLY",
		"zero-context Critics",
		`workspace: "inherit"`,
		"gh pr diff",
		"6-axis Critic Review Rubric",
		"BLOCKING",
		"ADVISORY",
		".bsq/critic-rubric.md",
		"BSQ_CRITIC_RUBRIC",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("expected %q in bsq-cos.md:\n%s", want, content)
		}
	}
}

func TestResolveMergePolicy(t *testing.T) {
	t.Setenv("BSQ_MERGE_POLICY", "")
	got, err := ResolveMergePolicy("")
	if err != nil || got != MergePolicyAuto {
		t.Fatalf("default ResolveMergePolicy() = (%q, %v), want (%q, nil)", got, err, MergePolicyAuto)
	}

	t.Setenv("BSQ_MERGE_POLICY", "ci-green")
	got, err = ResolveMergePolicy("")
	if err != nil || got != MergePolicyCIGreen {
		t.Fatalf("env ResolveMergePolicy() = (%q, %v), want (%q, nil)", got, err, MergePolicyCIGreen)
	}

	got, err = ResolveMergePolicy("  Human-Approval ")
	if err != nil || got != MergePolicyHumanApproval {
		t.Fatalf("explicit override ResolveMergePolicy() = (%q, %v), want (%q, nil)", got, err, MergePolicyHumanApproval)
	}

	got, err = ResolveMergePolicy("CI-GREEN")
	if err != nil || got != MergePolicyCIGreen {
		t.Fatalf("case-insensitive ResolveMergePolicy() = (%q, %v), want (%q, nil)", got, err, MergePolicyCIGreen)
	}

	if _, err := ResolveMergePolicy("invalid-policy"); err == nil {
		t.Fatalf("expected error for invalid merge policy, got nil")
	}
}

func TestRunUpInvalidMergePolicy(t *testing.T) {
	err := RunUp(UpOptions{
		Backend:     BackendAgy,
		MergePolicy: "bogus",
	})
	if err == nil || !strings.Contains(err.Error(), "invalid merge policy") {
		t.Fatalf("RunUp(bogus merge policy) = %v, want invalid merge policy error", err)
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

func TestResolveSessionEnv(t *testing.T) {
	got := ResolveSessionEnv(func(k string) string {
		switch k {
		case "BSQ_SESSION":
			return " FD-Primary "
		case "BUILDER_SESSION":
			return "FD-Legacy"
		}
		return ""
	})
	if got != "FD-Primary" {
		t.Fatalf("ResolveSessionEnv() = %q, want FD-Primary", got)
	}

	got = ResolveSessionEnv(func(k string) string {
		if k == "BUILDER_SESSION" {
			return " FD-Legacy "
		}
		return ""
	})
	if got != "FD-Legacy" {
		t.Fatalf("ResolveSessionEnv(fallback) = %q, want FD-Legacy", got)
	}
}

func TestDetectReposEnvAliases(t *testing.T) {
	t.Setenv("BSQ_REPOS", "")
	t.Setenv("BSQ_REPOS", "org/one org/two")
	t.Setenv("AGY_REPOS", "org/legacy")
	got := DetectRepos(nil)
	if len(got) != 2 || got[0] != "org/one" || got[1] != "org/two" {
		t.Fatalf("DetectRepos(BSQ_REPOS) = %v, want [org/one org/two]", got)
	}

	t.Setenv("BSQ_REPOS", "")
	got = DetectRepos(nil)
	if len(got) != 1 || got[0] != "org/legacy" {
		t.Fatalf("DetectRepos(AGY_REPOS fallback) = %v, want [org/legacy]", got)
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
	if _, err := AppendFleetMessage("Alpha", "FD-PM-Alpha", "FD-Core", "start PR 1"); err != nil {
		t.Fatalf("AppendFleetMessage #1: %v", err)
	}
	if _, err := AppendFleetMessage("Alpha", "FD-PM-Alpha", "FD-Web", "not for core"); err != nil {
		t.Fatalf("AppendFleetMessage #2: %v", err)
	}
	if _, err := AppendFleetMessage("Alpha", "FD-PM-Alpha", "@all", "sync meeting"); err != nil {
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
	coreUnread, err := ReadUnreadFleetMessages("Alpha", "FD-Core", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages FD-Core: %v", err)
	}
	if len(coreUnread) != 2 {
		t.Fatalf("expected 2 unread FD-Core messages after working hook, got %d", len(coreUnread))
	}
	coreAfterMark, err := ReadUnreadFleetMessages("Alpha", "FD-Core", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages FD-Core after mark: %v", err)
	}
	if len(coreAfterMark) != 0 {
		t.Fatalf("expected 0 unread FD-Core messages after mark-read, got %d", len(coreAfterMark))
	}

	// Session-start for PM receives unread messages addressed to FD-PM-Alpha or @all.
	if _, err := AppendFleetMessage("Alpha", "FD-Core", "FD-PM-Alpha", "[done] PR #42 merged"); err != nil {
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
	unreadPM, err := ReadUnreadFleetMessages("Alpha", "FD-PM-Alpha", true)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages PM: %v", err)
	}
	if len(unreadPM) != 2 || unreadPM[0].Seq != 3 || unreadPM[1].Seq != 4 {
		t.Fatalf("expected #3 and #4 unread for PM after session-start, got %+v", unreadPM)
	}
	unreadPMAfter, err := ReadUnreadFleetMessages("Alpha", "FD-PM-Alpha", false)
	if err != nil {
		t.Fatalf("ReadUnreadFleetMessages PM after mark: %v", err)
	}
	if len(unreadPMAfter) != 0 {
		t.Fatalf("expected 0 unread PM messages after mark-read, got %d", len(unreadPMAfter))
	}
}

func TestSessionPrefixHelpers(t *testing.T) {
	if !IsManagedSessionName("BS-App") {
		t.Fatal("IsManagedSessionName should match BS-*")
	}
	if IsManagedSessionName("FD-App") || IsManagedSessionName("other") {
		t.Fatal("IsManagedSessionName should reject non-BS session names")
	}

	if !IsPMSessionName("BS-PM-alpha") {
		t.Fatal("IsPMSessionName should match BS-PM-*")
	}
	if IsPMSessionName("BS-alpha") || IsPMSessionName("FD-PM-alpha") {
		t.Fatal("IsPMSessionName should reject non-BS-PM session names")
	}

	if got := TrimManagedSessionPrefix("BS-repo"); got != "repo" {
		t.Fatalf("TrimManagedSessionPrefix(BS-repo) = %q, want repo", got)
	}
	if got := TrimManagedSessionPrefix("custom"); got != "custom" {
		t.Fatalf("TrimManagedSessionPrefix(custom) = %q, want custom", got)
	}

	if proj, ok := TrimPMSessionPrefix("BS-PM-alpha"); !ok || proj != "alpha" {
		t.Fatalf("TrimPMSessionPrefix(BS-PM-alpha) = (%q, %v), want (alpha, true)", proj, ok)
	}
	if _, ok := TrimPMSessionPrefix("BS-alpha"); ok {
		t.Fatal("TrimPMSessionPrefix(BS-alpha) should return false")
	}

	if PMSessionName("alpha") != "BS-PM-alpha" {
		t.Fatal("unexpected session name helper output")
	}
	if !IsPMSessionForProject("BS-PM-alpha", "alpha") || !IsPMSessionForProject("BS-PM-alpha", "Alpha") {
		t.Fatal("IsPMSessionForProject should match BS-PM- case-insensitively")
	}
	if IsPMSessionForProject("BS-PM-alpha", "beta") {
		t.Fatal("IsPMSessionForProject should reject mismatched project")
	}

	onlyBSQ := []RexSessionInfo{{SessionID: "s1", Label: "BS-PM-alpha"}}
	if got := ResolveLivePMSession(onlyBSQ, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveLivePMSession = %q, want BS-PM-alpha", got)
	}
	if got := ResolveActivePMSession(onlyBSQ, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveActivePMSession = %q, want BS-PM-alpha", got)
	}

	both := []RexSessionInfo{
		{SessionID: "s1", Label: "FD-PM-alpha"},
		{SessionID: "s2", Label: "BS-PM-alpha"},
	}
	if got := ResolveLivePMSession(both, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveLivePMSession(both) = %q, want BS-PM-alpha", got)
	}
	if got := ResolveActivePMSession(nil, "alpha"); got != "BS-PM-alpha" {
		t.Fatalf("ResolveActivePMSession(none) = %q, want BS-PM-alpha", got)
	}
}
