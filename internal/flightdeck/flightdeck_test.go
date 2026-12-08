package flightdeck

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeriveSessionName(t *testing.T) {
	if got := DeriveSessionName("", "/home/pi/Code/FlightDeck", []string{"gofastercloud/FlightDeck"}); got != "FD-FlightDeck" {
		t.Fatalf("got %q, want FD-FlightDeck", got)
	}
	if got := DeriveSessionName("custom-fd", "/tmp/foo", nil); got != "custom-fd" {
		t.Fatalf("got %q, want custom-fd", got)
	}
	if got := DeriveSessionName("", "/tmp/my-app", nil); got != "FD-my-app" {
		t.Fatalf("got %q, want FD-my-app", got)
	}
}

func TestRunHookAndBlinkt(t *testing.T) {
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
		case "FLIGHTDECK_ROLE":
			return "orchestrator"
		case "FLIGHTDECK_SESSION":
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
	if calls[3].method != http.MethodDelete || calls[3].path != "/v1/lease/flightdeck-FD-FlightDeck-orchestrator" {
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
			Repo: "gofastercloud/FlightDeck",
			PRs: []PRItem{
				{
					Number:      7,
					Title:       "Go-native dashboard",
					URL:         "https://github.com/gofastercloud/FlightDeck/pull/7",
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

	// scripts/flightdeck_test.sh beats Makefile
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "scripts", "flightdeck_test.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if got := DetectTestCommand(dir, ""); got != "./scripts/flightdeck_test.sh" {
		t.Fatalf("flightdeck_test.sh detection failed: %q", got)
	}

	// .flightdeck.env beats scripts/flightdeck_test.sh
	_ = os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("# comment\nexport FLIGHTDECK_TEST_CMD=\"./scripts/custom.sh\"\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "./scripts/custom.sh" {
		t.Fatalf(".flightdeck.env detection failed: %q", got)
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
	_ = os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("FLIGHTDECK_TEST_CMD=true\n"), 0o644)
	fp2 := RepoFingerprint(dir)
	if fp2 == "" || fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after adding .flightdeck.env: fp1=%q fp2=%q", fp1, fp2)
	}
}

func TestRunTestBoardTimeout(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	code := RunTestBoard(dir, "sleep 5", time.Second, 150*time.Millisecond, true, &out)
	if code != 1 {
		t.Fatalf("expected exit code 1 on timeout, got %d", code)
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
	fetcher := func(repo string) ([]PRItem, error) {
		return []PRItem{{Number: 1, Title: "Initial PR", HeadRefName: "main"}}, nil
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
	brain := t.TempDir()
	coordID := "coord-conv-1"
	ctoID := "cto-conv-2"
	coordArt := filepath.Join(brain, coordID)
	ctoArt := filepath.Join(brain, ctoID)
	_ = os.MkdirAll(filepath.Join(coordArt, ".system_generated", "swarm"), 0o755)
	_ = os.MkdirAll(ctoArt, 0o755)
	membersJSON := `{"title":"Test","members":{"coordinator":{"conversation_id":"coord-conv-1","role":"coordinator"},"cto":{"conversation_id":"cto-conv-2","role":"worker"}}}`
	_ = os.WriteFile(filepath.Join(coordArt, ".system_generated", "swarm", "members.json"), []byte(membersJSON), 0o644)

	orchEnv := func(k string) string {
		switch k {
		case "FLIGHTDECK_ROLE":
			return "orchestrator"
		case "FLIGHTDECK_CTO_MODEL":
			return "gemini-4-neon-high"
		}
		return ""
	}

	// 1. Outside FlightDeck -> allow ({})
	var out bytes.Buffer
	RunHook("guard", strings.NewReader(`{"conversationId":"coord-conv-1","toolCall":{"name":"edit_file","args":{"Path":"/repo/main.go"}}}`), &out, "", func(string) string { return "" })
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected allow outside FlightDeck, got %q", out.String())
	}

	// 2. CoS editing repo file -> DENY
	out.Reset()
	payload := `{"conversationId":"` + coordID + `","artifactDirectoryPath":"` + coordArt + `","toolCall":{"name":"edit_file","args":{"Path":"/repo/main.go"}}}`
	RunHook("guard", strings.NewReader(payload), &out, "", orchEnv)
	if !strings.Contains(out.String(), `"decision":"deny"`) || !strings.Contains(out.String(), `gemini-4-neon-high`) {
		t.Fatalf("expected deny for CoS repo edit, got %q", out.String())
	}

	// 3. CoS writing inside artifact directory -> allow
	out.Reset()
	artPayload := `{"conversationId":"` + coordID + `","artifactDirectoryPath":"` + coordArt + `","toolCall":{"name":"write_file","args":{"Path":"` + filepath.Join(coordArt, "retro.md") + `"}}}`
	RunHook("guard", strings.NewReader(artPayload), &out, "", orchEnv)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected allow for CoS artifact write, got %q", out.String())
	}

	// 4. CTO swarm worker editing repo file -> allow
	out.Reset()
	ctoPayload := `{"conversationId":"` + ctoID + `","artifactDirectoryPath":"` + ctoArt + `","toolCall":{"name":"edit_file","args":{"Path":"/repo/main.go"}}}`
	RunHook("guard", strings.NewReader(ctoPayload), &out, "", orchEnv)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected allow for CTO worker repo edit, got %q", out.String())
	}
}

func TestEnsureCosRules(t *testing.T) {
	home := t.TempDir()
	dir, err := EnsureCosRules(home)
	if err != nil {
		t.Fatalf("EnsureCosRules failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("missing AGENTS.md: %v", err)
	}
	if !strings.Contains(string(data), "Hard Boundary: No Hands on Keyboard") || !strings.Contains(string(data), `"cto"`) {
		t.Fatalf("unexpected AGENTS.md content:\n%s", string(data))
	}
}
