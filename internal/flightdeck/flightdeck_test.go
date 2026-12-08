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
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if got := DetectTestCommand(dir, ""); got != "go test ./..." {
		t.Fatalf("go.mod detection failed: %q", got)
	}
}
