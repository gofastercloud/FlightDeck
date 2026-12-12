package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildAppManifest_MinimalScopedPermissions(t *testing.T) {
	t.Parallel()
	m := BuildAppManifest("TestApp", "http://127.0.0.1:12345/callback")
	if m.Name != "TestApp" || m.RedirectURL != "http://127.0.0.1:12345/callback" || m.Public {
		t.Fatalf("unexpected manifest metadata: %+v", m)
	}
	wantPerms := map[string]string{
		"contents":      "write",
		"pull_requests": "write",
		"issues":        "write",
		"checks":        "read",
		"metadata":      "read",
	}
	if len(m.DefaultPermissions) != len(wantPerms) {
		t.Fatalf("permissions count = %d, want %d: %+v", len(m.DefaultPermissions), len(wantPerms), m.DefaultPermissions)
	}
	for k, want := range wantPerms {
		if got := m.DefaultPermissions[k]; got != want {
			t.Errorf("permission[%q] = %q, want %q", k, got, want)
		}
	}
}

func TestParseSetupArgs(t *testing.T) {
	t.Parallel()
	opts, help, err := ParseSetupArgs([]string{"--org", "acme", "--name", "bsq-acme", "--no-browser", "--timeout", "30s"}, SetupOptions{})
	if err != nil || help {
		t.Fatalf("unexpected parse result: help=%v err=%v", help, err)
	}
	if opts.Org != "acme" || opts.AppName != "bsq-acme" || !opts.NoBrowser || opts.Timeout != 30*time.Second {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}

	_, help, err = ParseSetupArgs([]string{"--help"}, SetupOptions{})
	if err != nil || !help {
		t.Fatalf("expected help=true err=nil, got help=%v err=%v", help, err)
	}

	if _, _, err := ParseSetupArgs([]string{"--bogus"}, SetupOptions{}); err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestRunGHSetup_ManifestFlow_Persists0600AndLeaksZeroSecrets(t *testing.T) {
	t.Parallel()
	_, pkcs1PEM, _ := generateTestRSAKeyPair(t)
	const (
		secretClient = "super-secret-client-secret-999"
		secretHook   = "super-secret-webhook-secret-888"
	)

	var conversionCalls atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/code-xyz/conversions" {
			t.Fatalf("unexpected API call: %s %s", r.Method, r.URL.String())
		}
		conversionCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":             98765,
			"slug":           "bordersquirrel-test",
			"name":           "BorderSquirrel Test",
			"html_url":       "https://github.com/apps/bordersquirrel-test",
			"pem":            string(pkcs1PEM),
			"client_id":      "Iv1.123456",
			"client_secret":  secretClient,
			"webhook_secret": secretHook,
		})
	}))
	defer apiSrv.Close()

	cfgDir := filepath.Join(t.TempDir(), "bsq-cfg")
	var stdout, stderr bytes.Buffer
	var capturedSetupURL string

	res, err := RunGHSetup(context.Background(), SetupOptions{
		Org:        "my-org",
		AppName:    "BorderSquirrel Test",
		WebBaseURL: "https://github.example.test",
		APIBaseURL: apiSrv.URL,
		ConfigDir:  cfgDir,
		Timeout:    5 * time.Second,
		Stdout:     &stdout,
		Stderr:     &stderr,
		OpenURL: func(setupURL string) error {
			capturedSetupURL = setupURL
			go func() {
				resp, err := http.Get(setupURL)
				if err != nil {
					t.Errorf("GET %s: %v", setupURL, err)
					return
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()

				htmlStr := string(body)
				if !strings.Contains(htmlStr, "https://github.example.test/organizations/my-org/settings/apps/new?state=") {
					t.Errorf("manifest form missing org action URL: %s", htmlStr)
					return
				}
				stateRe := regexp.MustCompile(`name="state" value="([^"]+)"`)
				m := stateRe.FindStringSubmatch(htmlStr)
				if len(m) != 2 {
					t.Errorf("state input not found in HTML")
					return
				}
				state := html.UnescapeString(m[1])
				cbResp, err := http.Get(setupURL + "callback?code=code-xyz&state=" + state)
				if err != nil {
					t.Errorf("GET callback: %v", err)
					return
				}
				_ = cbResp.Body.Close()
				if cbResp.StatusCode != http.StatusOK {
					t.Errorf("callback status = %d, want 200", cbResp.StatusCode)
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunGHSetup failed: %v", err)
	}
	if conversionCalls.Load() != 1 {
		t.Fatalf("conversion calls = %d, want 1", conversionCalls.Load())
	}
	if res.AppID != "98765" || res.InstallURL != "https://github.com/apps/bordersquirrel-test/installations/new" {
		t.Fatalf("unexpected SetupResult: %+v", res)
	}

	// Verify 0700 dir and 0600 files.
	dirInfo, err := os.Stat(cfgDir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("config dir perm = %v err=%v, want 0700", dirInfo.Mode().Perm(), err)
	}
	for _, p := range []string{res.EnvPath, res.PrivateKey} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("file %s perm = %04o, want 0600", p, info.Mode().Perm())
		}
	}
	envBytes, _ := os.ReadFile(res.EnvPath)
	if !strings.Contains(string(envBytes), "BSQ_GH_APP_ID=98765\n") {
		t.Fatalf("unexpected github-app.env:\n%s", string(envBytes))
	}

	// Verify zero secret leakage in stdout/stderr/env.
	combinedOut := stdout.String() + "\n" + stderr.String()
	for _, secret := range []string{"BEGIN RSA PRIVATE KEY", secretClient, secretHook} {
		if strings.Contains(combinedOut, secret) {
			t.Fatalf("secret %q leaked to stdout/stderr", secret)
		}
		if strings.Contains(string(envBytes), secret) {
			t.Fatalf("secret %q leaked into github-app.env", secret)
		}
	}

	// Verify loopback listener is cleanly torn down.
	if _, err := http.Get(capturedSetupURL); err == nil {
		t.Fatalf("expected loopback server %s to be closed after RunGHSetup", capturedSetupURL)
	}
}

func TestRunGHSetup_CSRFStateMismatchRejected(t *testing.T) {
	t.Parallel()
	var conversionCalls atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conversionCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer apiSrv.Close()

	cfgDir := filepath.Join(t.TempDir(), "bsq-cfg")
	_, err := RunGHSetup(context.Background(), SetupOptions{
		APIBaseURL: apiSrv.URL,
		ConfigDir:  cfgDir,
		Timeout:    5 * time.Second,
		Stdout:     io.Discard,
		Stderr:     io.Discard,
		OpenURL: func(setupURL string) error {
			go func() {
				resp, err := http.Get(setupURL + "callback?code=evil-code&state=wrong-state")
				if err == nil {
					if resp.StatusCode != http.StatusBadRequest {
						t.Errorf("expected 400 on CSRF mismatch, got %d", resp.StatusCode)
					}
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "CSRF state mismatch") {
		t.Fatalf("expected CSRF state mismatch error, got %v", err)
	}
	if conversionCalls.Load() != 0 {
		t.Fatalf("conversion API should not be called on CSRF mismatch")
	}
}

func TestRunGHSetup_TimeoutAndCleanTeardown(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	_, err := RunGHSetup(context.Background(), SetupOptions{
		NoBrowser: true,
		Timeout:   60 * time.Millisecond,
		ConfigDir: t.TempDir(),
		Stdout:    &stdout,
		Stderr:    io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if !strings.Contains(stdout.String(), "http://127.0.0.1:") {
		t.Fatalf("expected printed loopback URL in --no-browser mode, got: %s", stdout.String())
	}
}

func TestVerifyGHAppSetup_DiscoversSingleInstallationAndVerifies(t *testing.T) {
	t.Parallel()
	_, pkcs1PEM, _ := generateTestRSAKeyPair(t)
	const mintedToken = "ghs_verify_secret_token_123"

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 777, "account": map[string]any{"login": "gofastercloud"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/777/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      mintedToken,
				"expires_at": time.Now().Add(time.Hour),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2})
		default:
			t.Fatalf("unexpected API call: %s %s", r.Method, r.URL.String())
		}
	}))
	defer apiSrv.Close()

	cfgDir := t.TempDir()
	if err := writeSecureFile0600(filepath.Join(cfgDir, "github-app.pem"), pkcs1PEM); err != nil {
		t.Fatal(err)
	}
	if err := writeGHAppEnvFile(filepath.Join(cfgDir, "github-app.env"), "12345", "", apiSrv.URL); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	res, err := VerifyGHAppSetup(context.Background(), SetupOptions{
		ConfigDir: cfgDir,
		Stdout:    &stdout,
		Stderr:    io.Discard,
	})
	if err != nil {
		t.Fatalf("VerifyGHAppSetup failed: %v", err)
	}
	if !res.Verified || res.InstallID != "777" {
		t.Fatalf("unexpected VerifyGHAppSetup result: %+v", res)
	}
	envBytes, _ := os.ReadFile(filepath.Join(cfgDir, "github-app.env"))
	if !strings.Contains(string(envBytes), "BSQ_GH_APP_INSTALLATION_ID=777\n") {
		t.Fatalf("expected updated installation ID in env file:\n%s", string(envBytes))
	}
	if strings.Contains(stdout.String(), mintedToken) || strings.Contains(stdout.String(), "BEGIN RSA PRIVATE KEY") {
		t.Fatalf("secret leaked in stdout: %s", stdout.String())
	}
}
