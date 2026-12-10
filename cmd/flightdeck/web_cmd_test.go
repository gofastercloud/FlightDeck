package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
	"github.com/gofastercloud/FlightDeck/internal/webpush"
)

func TestWebInitCmd(t *testing.T) {
	dir := t.TempDir()
	vapidPath := filepath.Join(dir, "webpush-vapid.json")
	subsPath := filepath.Join(dir, "webpush-subs.json")

	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"init", "--json"}, &stdout, &stderr, webRuntimeDeps{
		VAPIDPath: vapidPath,
		SubsPath:  subsPath,
	})
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	var out map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["public_key"] == "" || out["vapid_path"] != vapidPath || out["subs_path"] != subsPath {
		t.Fatalf("unexpected init output: %+v", out)
	}
	if _, err := os.Stat(vapidPath); err != nil {
		t.Fatalf("expected vapid key file: %v", err)
	}
}

func TestWebStatusCmd(t *testing.T) {
	dir := t.TempDir()
	subsPath := filepath.Join(dir, "subs.json")
	store := webpush.NewStore(subsPath)
	if err := store.Upsert(webpush.Subscription{
		Endpoint: "https://fcm.googleapis.com/fcm/send/sub-status",
		Keys:     validTestSubKeys(t),
	}); err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v1/health" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"status":"ok"}`)),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		}),
	}

	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			if name == "tailscale" && len(args) >= 2 && args[0] == "funnel" {
				return []byte("No serve config\n"), nil
			}
			return nil, nil
		},
	}

	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"status", "--listen", "127.0.0.1:19501", "--origin", "https://box.ts.net", "--json"}, &stdout, &stderr, webRuntimeDeps{
		SubsPath:   subsPath,
		HTTPClient: httpClient,
		Runner:     runner,
		LookPath:   func(string) (string, error) { return "/usr/bin/tailscale", nil },
		Getenv:     func(string) string { return "" },
	})
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	var rep webStatusReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Healthy || rep.SubscriptionCount != 1 || rep.FunnelStatus != "PASS" || rep.PublicOrigin != "https://box.ts.net" || rep.BasePath != "/flightdeck" || rep.PublicURL != "https://box.ts.net/flightdeck/" {
		t.Fatalf("unexpected status report: %+v", rep)
	}
}

func TestWebDaemonDarwin(t *testing.T) {
	home := t.TempDir()
	stateHome := filepath.Join(home, "state")
	runner := &fakeWebRunner{}
	opts := DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/usr/local/bin/flightdeck",
		UID:     "501",
		Getenv: func(k string) string {
			if k == "XDG_STATE_HOME" {
				return stateHome
			}
			return ""
		},
		Runner: runner,
	}

	var printOut, printErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--print"}, &printOut, &printErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("print code=%d err=%s", code, printErr.String())
	}
	plistText := printOut.String()
	for _, want := range []string{
		"<string>dev.flightdeck.web</string>",
		"<string>/usr/local/bin/flightdeck</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		filepath.Join(stateHome, "flightdeck", "web.log"),
	} {
		if !strings.Contains(plistText, want) {
			t.Fatalf("plist missing %q:\n%s", want, plistText)
		}
	}

	var instOut, instErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--install"}, &instOut, &instErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("install code=%d err=%s", code, instErr.String())
	}
	plistPath := LaunchdPlistPath(home)
	if _, err := os.Stat(plistPath); err != nil {
		t.Fatalf("expected plist at %s: %v", plistPath, err)
	}
	if len(runner.calls) != 2 || runner.calls[0].name != "launchctl" || runner.calls[1].args[0] != "bootstrap" {
		t.Fatalf("unexpected launchctl calls: %+v", runner.calls)
	}

	runner.calls = nil
	var uninstOut, uninstErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--uninstall"}, &uninstOut, &uninstErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("uninstall code=%d err=%s", code, uninstErr.String())
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("expected plist removed, err=%v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].args[0] != "bootout" {
		t.Fatalf("unexpected uninstall launchctl calls: %+v", runner.calls)
	}
}

func TestWebDaemonLinux(t *testing.T) {
	home := t.TempDir()
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			if name == "loginctl" {
				return []byte("Linger=no\n"), nil
			}
			return nil, nil
		},
	}
	opts := DaemonOptions{
		GOOS:     "linux",
		Home:     home,
		BinPath:  "/home/pi/.local/bin/flightdeck",
		Username: "pi",
		Getenv:   func(string) string { return "" },
		Runner:   runner,
	}

	var instOut, instErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--install"}, &instOut, &instErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("install code=%d err=%s", code, instErr.String())
	}
	unitPath := SystemdUnitPath(home, "")
	data, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("expected unit at %s: %v", unitPath, err)
	}
	unitText := string(data)
	for _, want := range []string{
		"ExecStart=/home/pi/.local/bin/flightdeck web serve",
		"Restart=always",
		"RestartSec=3",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unitText, want) {
			t.Fatalf("unit missing %q:\n%s", want, unitText)
		}
	}
	if !strings.Contains(instOut.String(), "sudo loginctl enable-linger pi") {
		t.Fatalf("expected linger advice, got:\n%s", instOut.String())
	}

	runner.calls = nil
	var uninstOut, uninstErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--uninstall"}, &uninstOut, &uninstErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("uninstall code=%d err=%s", code, uninstErr.String())
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("expected unit removed, err=%v", err)
	}
}

func TestWebServeRejectsWildcardBind(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"serve", "--listen", "0.0.0.0:19501"}, &stdout, &stderr, webRuntimeDeps{
		VAPIDPath: filepath.Join(dir, "vapid.json"),
		SubsPath:  filepath.Join(dir, "subs.json"),
		Getenv:    func(string) string { return "" },
	})
	if code != 1 {
		t.Fatalf("expected exit code 1 on wildcard bind, got %d", code)
	}
	if !strings.Contains(stderr.String(), "loopback") {
		t.Fatalf("expected loopback error, got %q", stderr.String())
	}
}

func TestWebServeStaticHandlerWired(t *testing.T) {
	dir := t.TempDir()
	cfg := flightdeck.ResolveWebConfig(dir, flightdeck.WebConfig{}, func(string) string { return "" }, nil)
	srv, _, sse, err := buildWebServeServer(cfg, "", webRuntimeDeps{
		VAPIDPath: filepath.Join(dir, "vapid.json"),
		SubsPath:  filepath.Join(dir, "subs.json"),
	}, &fakeWebRunner{})
	if err != nil {
		t.Fatalf("buildWebServeServer: %v", err)
	}
	defer sse.Close()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:19501"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html>") {
		t.Fatalf("GET / status=%d body=%q", rec.Code, rec.Body.String())
	}

	swReq := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	swReq.Host = "127.0.0.1:19501"
	swRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(swRec, swReq)
	if swRec.Code != http.StatusOK {
		t.Fatalf("GET /sw.js status=%d", swRec.Code)
	}
	if got := swRec.Header().Get("Service-Worker-Allowed"); got != "/flightdeck/" {
		t.Fatalf("Service-Worker-Allowed=%q, want /flightdeck/", got)
	}
}

func TestWebServeBiometricFlagAndWiring(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"serve", "--biometric", "bogus"}, &stdout, &stderr, webRuntimeDeps{
		VAPIDPath:         filepath.Join(dir, "vapid.json"),
		SubsPath:          filepath.Join(dir, "subs.json"),
		WebAuthnCredsPath: filepath.Join(dir, "creds.json"),
		Getenv:            func(string) string { return "" },
	})
	if code != 1 {
		t.Fatalf("expected exit code 1 on invalid --biometric, got %d", code)
	}
	if !strings.Contains(stderr.String(), "FLIGHTDECK_WEB_BIOMETRIC") {
		t.Fatalf("expected descriptive biometric error, got %q", stderr.String())
	}

	cfg := flightdeck.ResolveWebConfig(dir, flightdeck.WebConfig{
		PublicOrigin: "https://box.tail123.ts.net",
		Biometric:    "destructive",
	}, func(string) string { return "" }, nil)
	srv, _, sse, err := buildWebServeServer(cfg, "", webRuntimeDeps{
		VAPIDPath:         filepath.Join(dir, "vapid.json"),
		SubsPath:          filepath.Join(dir, "subs.json"),
		WebAuthnCredsPath: filepath.Join(dir, "creds.json"),
	}, &fakeWebRunner{})
	if err != nil {
		t.Fatalf("buildWebServeServer: %v", err)
	}
	defer sse.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/webauthn/status", nil)
	req.Host = "127.0.0.1:19501"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/webauthn/status status=%d body=%s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status["mode"] != "destructive" || status["rp_id"] != "box.tail123.ts.net" {
		t.Fatalf("unexpected webauthn status: %+v", status)
	}
}

func TestWebStatusBasePathOutput(t *testing.T) {
	dir := t.TempDir()
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"status":"ok"}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, _ string, _ ...string) ([]byte, error) {
			return []byte("No serve config\n"), nil
		},
	}

	// Default base-path (/flightdeck) -> Origin: https://box.ts.net/flightdeck/
	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"status", "--origin", "https://box.ts.net/"}, &stdout, &stderr, webRuntimeDeps{
		SubsPath:   filepath.Join(dir, "subs.json"),
		HTTPClient: httpClient,
		Runner:     runner,
		LookPath:   func(string) (string, error) { return "/usr/bin/tailscale", nil },
		Getenv:     func(string) string { return "" },
	})
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Origin:        https://box.ts.net/flightdeck/\n") {
		t.Fatalf("unexpected status output:\n%s", stdout.String())
	}

	// Explicit root base-path (/) -> Origin: https://box.ts.net/ (no double slash)
	stdout.Reset()
	stderr.Reset()
	code = runWebCmdWithDeps([]string{"status", "--origin", "https://box.ts.net/", "--base-path", "/"}, &stdout, &stderr, webRuntimeDeps{
		SubsPath:   filepath.Join(dir, "subs.json"),
		HTTPClient: httpClient,
		Runner:     runner,
		LookPath:   func(string) (string, error) { return "/usr/bin/tailscale", nil },
		Getenv:     func(string) string { return "" },
	})
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Origin:        https://box.ts.net/\n") {
		t.Fatalf("unexpected root status output:\n%s", stdout.String())
	}
}

func TestWebServeTailscaleSetPath(t *testing.T) {
	dir := t.TempDir()
	var gotName string
	var gotArgs []string
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			gotName = name
			gotArgs = append([]string(nil), args...)
			return []byte("simulated stop"), os.ErrPermission
		},
	}

	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"serve", "--tailscale-serve", "--base-path", "flightdeck/"}, &stdout, &stderr, webRuntimeDeps{
		VAPIDPath:         filepath.Join(dir, "vapid.json"),
		SubsPath:          filepath.Join(dir, "subs.json"),
		WebAuthnCredsPath: filepath.Join(dir, "creds.json"),
		Runner:            runner,
		Getenv:            func(string) string { return "" },
	})
	if code != 1 {
		t.Fatalf("expected exit 1 from simulated tailscale error, got %d", code)
	}
	want := []string{"serve", "--bg", "--set-path", "/flightdeck", "http://127.0.0.1:19501"}
	if gotName != "tailscale" || strings.Join(gotArgs, "|") != strings.Join(want, "|") {
		t.Fatalf("tailscale call = %s %v, want tailscale %v", gotName, gotArgs, want)
	}
}
