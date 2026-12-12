package cli

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/web"
	"github.com/gofastercloud/bordersquirrel/internal/webpush"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestBuildWebServeServerDocsNot501(t *testing.T) {
	dir := t.TempDir()
	srv, _, _, err := buildWebServeServer(bsq.WebConfig{
		ListenAddr: "127.0.0.1:0",
		Biometric:  "off",
	}, "", webRuntimeDeps{
		VAPIDPath:         filepath.Join(dir, "vapid.json"),
		SubsPath:          filepath.Join(dir, "subs.json"),
		WebAuthnCredsPath: filepath.Join(dir, "webauthn.json"),
	}, nil)
	if err != nil {
		t.Fatalf("buildWebServeServer: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/sessions/local/nonexistent/docs", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusNotImplemented {
		t.Fatalf("GET docs returned 501 Not Implemented: %s", rec.Body.String())
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET docs for unknown session: got %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
}

type recordedCmd struct {
	name  string
	args  []string
	stdin string
}

type fakeWebRunner struct {
	calls []recordedCmd
	fn    func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

func (f *fakeWebRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, recordedCmd{
		name:  name,
		args:  append([]string(nil), args...),
		stdin: string(stdin),
	})
	if f.fn != nil {
		return f.fn(ctx, stdin, name, args...)
	}
	return nil, nil
}

func validTestSubKeys(t *testing.T) webpush.SubscriptionKeys {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return webpush.SubscriptionKeys{
		P256dh: base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(auth),
	}
}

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
	if !rep.Healthy || rep.SubscriptionCount != 1 || rep.FunnelStatus != "PASS" || rep.PublicOrigin != "https://box.ts.net" || rep.BasePath != "/bsq" || rep.PublicURL != "https://box.ts.net/bsq/" {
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
		filepath.Join(stateHome, "bsq", "web.log"),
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
	cfg := bsq.ResolveWebConfig(dir, bsq.WebConfig{}, func(string) string { return "" }, nil)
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
	if got := swRec.Header().Get("Service-Worker-Allowed"); got != "/bsq/" {
		t.Fatalf("Service-Worker-Allowed=%q, want /bsq/", got)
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
	if !strings.Contains(stderr.String(), "BSQ_WEB_BIOMETRIC") {
		t.Fatalf("expected descriptive biometric error, got %q", stderr.String())
	}

	cfg := bsq.ResolveWebConfig(dir, bsq.WebConfig{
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

	// Default base-path (/bsq) -> Origin: https://box.ts.net/bsq/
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
	if !strings.Contains(stdout.String(), "Origin:        https://box.ts.net/bsq/\n") {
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
	want := []string{"serve", "--bg", "--set-path", "/flightdeck", "http://127.0.0.1:19501/flightdeck"}
	if gotName != "tailscale" || strings.Join(gotArgs, "|") != strings.Join(want, "|") {
		t.Fatalf("tailscale call = %s %v, want tailscale %v", gotName, gotArgs, want)
	}
}

func TestWebServeTailscaleMountBSQ(t *testing.T) {
	dir := t.TempDir()
	var calls [][]string
	runner := &fakeWebRunner{
		fn: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return nil, nil
		},
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var stdout, stderr bytes.Buffer
	code := runWebCmdWithDeps([]string{"serve", "--tailscale-serve", "--listen", ln.Addr().String()}, &stdout, &stderr, webRuntimeDeps{
		VAPIDPath:         filepath.Join(dir, "vapid.json"),
		SubsPath:          filepath.Join(dir, "subs.json"),
		WebAuthnCredsPath: filepath.Join(dir, "creds.json"),
		Runner:            runner,
		Getenv:            func(string) string { return "" },
		DiscoverOrigin:    func() string { return "https://box.ts.net" },
		GitEmail:          func() string { return "dev@example.com" },
	})
	// Listen fails because port is already in use, after tailscale serve ran.
	if code != 1 {
		t.Fatalf("expected exit 1 from busy port, got %d", code)
	}
	if len(calls) != 1 {
		t.Fatalf("expected 1 tailscale call (/bsq), got %d: %v", len(calls), calls)
	}
	wantPrimary := []string{"tailscale", "serve", "--bg", "--set-path", "/bsq", "http://" + ln.Addr().String() + "/bsq"}
	if strings.Join(calls[0], "|") != strings.Join(wantPrimary, "|") {
		t.Fatalf("primary tailscale call = %v, want %v", calls[0], wantPrimary)
	}
}

func TestPushTestRoute(t *testing.T) {
	dir := t.TempDir()
	vapid, err := webpush.LoadOrCreateVAPIDKeys(filepath.Join(dir, "vapid.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := webpush.NewStore(filepath.Join(dir, "subs.json"))

	sub1Endpoint := "https://fcm.googleapis.com/fcm/send/push-test-ok"
	sub2Endpoint := "https://fcm.googleapis.com/fcm/send/push-test-gone"

	var deliveredCount int
	sender := webpush.NewSender(vapid, store, "mailto:test@example.com")
	sender.Client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			deliveredCount++
			if req.Header.Get("Authorization") == "" || req.Header.Get("Content-Encoding") != "aes128gcm" {
				t.Fatalf("missing VAPID/ECE headers: %+v", req.Header)
			}
			status := http.StatusCreated
			if req.URL.String() == sub2Endpoint {
				status = http.StatusGone
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	srv := web.NewServer(web.Config{BasePath: "/flightdeck"}, web.ServerDependencies{
		ExtraRoutes: func(mux *http.ServeMux) {
			web.RegisterPushRoutes(mux, vapid, store, sender, "https://box.ts.net", "/flightdeck")
		},
	})
	defer srv.SSE().Close()

	// 1. Wrong method -> 405 Method Not Allowed.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/push/test", nil)
	getReq.Host = "127.0.0.1:19501"
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/v1/push/test: status=%d, want 405", getRec.Code)
	}

	// 2. Zero subscriptions -> 400 Bad Request with expected JSON error.
	emptyReq := httptest.NewRequest(http.MethodPost, "/api/v1/push/test", nil)
	emptyReq.Host = "127.0.0.1:19501"
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(emptyRec, emptyReq)
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/v1/push/test (0 subs): status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
	}
	var errBody map[string]string
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if errBody["error"] != "no push subscriptions registered" {
		t.Fatalf("unexpected error=%q", errBody["error"])
	}

	// 3. Base-path route (/flightdeck/api/v1/push/test) also enforces 0-sub 400.
	baseEmptyReq := httptest.NewRequest(http.MethodPost, "/flightdeck/api/v1/push/test", nil)
	baseEmptyReq.Host = "127.0.0.1:19501"
	baseEmptyReq.Header.Set("Content-Type", "application/json")
	baseEmptyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(baseEmptyRec, baseEmptyReq)
	if baseEmptyRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /flightdeck/api/v1/push/test (0 subs): status=%d body=%s", baseEmptyRec.Code, baseEmptyRec.Body.String())
	}

	// 4. Register two subscriptions (one succeeds with 201, one expires with 410) -> 200 OK with counts & pruning.
	keys := validTestSubKeys(t)
	if err := store.Upsert(webpush.Subscription{Endpoint: sub1Endpoint, Keys: keys}); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(webpush.Subscription{Endpoint: sub2Endpoint, Keys: keys}); err != nil {
		t.Fatal(err)
	}

	okReq := httptest.NewRequest(http.MethodPost, "/flightdeck/api/v1/push/test", nil)
	okReq.Host = "127.0.0.1:19501"
	okReq.Header.Set("Content-Type", "application/json")
	okRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("POST /flightdeck/api/v1/push/test: status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	var counts map[string]int
	if err := json.Unmarshal(okRec.Body.Bytes(), &counts); err != nil {
		t.Fatal(err)
	}
	if counts["sent"] != 1 || counts["failed"] != 1 || counts["pruned"] != 1 {
		t.Fatalf("unexpected counts: %+v", counts)
	}
	if deliveredCount != 2 {
		t.Fatalf("expected 2 push delivery attempts, got %d", deliveredCount)
	}

	// Verify expired 410 subscription was pruned from store.
	remaining, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].Endpoint != sub1Endpoint {
		t.Fatalf("expected only %s remaining after prune, got %+v", sub1Endpoint, remaining)
	}
}

func TestResolveVAPIDSubjectPrecedence(t *testing.T) {
	cases := []struct {
		name, explicit, email, origin string
		want                          string
		wantWarn                      bool
	}{
		{"explicit wins", "mailto:ops@example.com", "me@example.org", "https://box.ts.net", "mailto:ops@example.com", false},
		{"git email", "", "me@example.org", "https://box.ts.net", "mailto:me@example.org", false},
		{"localhost email falls to origin", "", "me@localhost", "https://box.ts.net", "https://box.ts.net", false},
		{".local email falls to origin", "", "me@mac.local", "https://box.ts.net:8443", "https://box.ts.net", false},
		{"no-dot domain rejected", "", "me@corp", "https://box.ts.net", "https://box.ts.net", false},
		{"whitespace email rejected", "", "me @example.org", "https://box.ts.net", "https://box.ts.net", false},
		{"empty local rejected", "", "@example.org", "", bsq.DefaultWebVAPIDSubject, true},
		{"IP origin rejected", "", "", "https://100.64.0.1", bsq.DefaultWebVAPIDSubject, true},
		{"http origin rejected", "", "", "http://box.ts.net", bsq.DefaultWebVAPIDSubject, true},
		{"fallback warns", "", "", "", bsq.DefaultWebVAPIDSubject, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, warn := resolveVAPIDSubject(tc.explicit, tc.email, tc.origin)
			if got != tc.want {
				t.Fatalf("subject = %q, want %q", got, tc.want)
			}
			if (warn != "") != tc.wantWarn {
				t.Fatalf("warn = %q, wantWarn %v", warn, tc.wantWarn)
			}
		})
	}
}

func TestResolveGitEmailInjectable(t *testing.T) {
	got := resolveGitEmail(webRuntimeDeps{GitEmail: func() string { return "x@example.com" }})
	if got != "x@example.com" {
		t.Fatalf("got %q", got)
	}
}
