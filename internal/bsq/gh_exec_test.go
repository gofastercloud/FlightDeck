package bsq

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubRoleTokenSource struct {
	token string
	err   error

	calls    int
	lastRole string
	lastRepo []string
}

func (s *stubRoleTokenSource) TokenFor(_ context.Context, role string, repositories ...string) (string, error) {
	s.calls++
	s.lastRole = role
	s.lastRepo = append([]string(nil), repositories...)
	if s.err != nil {
		return "", s.err
	}
	return s.token, nil
}

func writeFakeGHBinary(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "gh")
	script := `#!/bin/sh
set -eu
if [ "${FAKE_GH_EXIT:-0}" != "0" ]; then
  echo "fake-gh-stderr" >&2
  exit "${FAKE_GH_EXIT}"
fi
printf "GH_TOKEN=%s\n" "${GH_TOKEN:-}"
printf "GITHUB_TOKEN=%s\n" "${GITHUB_TOKEN:-}"
printf "GH_CONFIG_DIR=%s\n" "${GH_CONFIG_DIR:-}"
printf "ARGS=%s\n" "$*"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	return path
}

func TestRunGHWrapper_InjectsTokenInChildEnvAndPropagatesExitCode(t *testing.T) {
	t.Parallel()
	binDir := t.TempDir()
	fakeGH := writeFakeGHBinary(t, binDir)
	emptyGHConfig := t.TempDir()

	const secretToken = "ghs_super_secret_install_token_123"
	ts := &stubRoleTokenSource{token: secretToken}

	var stdout, stderr bytes.Buffer
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"GH_CONFIG_DIR=" + emptyGHConfig,
		"GITHUB_TOKEN=stale_pat_should_be_stripped",
	}

	code, err := RunGHWrapper(context.Background(), GHExecOptions{
		GHBin:       fakeGH,
		Role:        "cto",
		Repos:       []string{"gofastercloud/bordersquirrel"},
		BaseEnv:     baseEnv,
		TokenSource: ts,
		Stdout:      &stdout,
		Stderr:      &stderr,
	}, []string{"pr", "list", "--json", "number", "--help"})
	if err != nil {
		t.Fatalf("RunGHWrapper unexpected error: %v", err)
	}
	if code != 0 {
		t.Fatalf("RunGHWrapper exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if ts.calls != 1 || ts.lastRole != "cto" || !reflect.DeepEqual(ts.lastRepo, []string{"bordersquirrel"}) {
		t.Fatalf("unexpected TokenFor call: calls=%d role=%q repos=%v", ts.calls, ts.lastRole, ts.lastRepo)
	}

	out := stdout.String()
	if !strings.Contains(out, "GH_TOKEN="+secretToken+"\n") {
		t.Fatalf("expected GH_TOKEN in child env output, got:\n%s", out)
	}
	if !strings.Contains(out, "GITHUB_TOKEN=\n") {
		t.Fatalf("expected conflicting GITHUB_TOKEN to be stripped, got:\n%s", out)
	}
	if !strings.Contains(out, "GH_CONFIG_DIR="+emptyGHConfig+"\n") {
		t.Fatalf("expected empty GH_CONFIG_DIR preserved, got:\n%s", out)
	}
	if !strings.Contains(out, "ARGS=pr list --json number --help\n") {
		t.Fatalf("expected args forwarded verbatim, got:\n%s", out)
	}
	if os.Getenv("GH_TOKEN") == secretToken {
		t.Fatal("GH_TOKEN leaked into parent process environment")
	}

	// Verify non-zero exit code propagation returns (exitCode, nil).
	stdout.Reset()
	stderr.Reset()
	code, err = RunGHWrapper(context.Background(), GHExecOptions{
		GHBin:       fakeGH,
		BaseEnv:     append(baseEnv, "FAKE_GH_EXIT=42"),
		TokenSource: ts,
		Stdout:      &stdout,
		Stderr:      &stderr,
	}, []string{"issue", "view", "999"})
	if err != nil {
		t.Fatalf("RunGHWrapper non-zero exit returned unexpected error: %v", err)
	}
	if code != 42 {
		t.Fatalf("RunGHWrapper exit code = %d, want 42", code)
	}
	if strings.Contains(stderr.String(), secretToken) {
		t.Fatal("secret token leaked into stderr")
	}
}

func TestGHCommandEnv_FallbackWhenUnconfiguredAndErrorWhenBroken(t *testing.T) {
	t.Parallel()
	emptyConfigDir := t.TempDir()
	baseEnv := []string{
		"HOME=" + t.TempDir(),
		"BSQ_GH_APP_CONFIG_DIR=" + emptyConfigDir,
		"GH_TOKEN=existing_cli_token",
	}

	env, usedApp, err := GHCommandEnv(context.Background(), GHExecOptions{
		BaseEnv: baseEnv,
	})
	if err != nil {
		t.Fatalf("unconfigured GHCommandEnv returned error: %v", err)
	}
	if usedApp {
		t.Fatal("expected usedApp=false when GitHub App is not configured")
	}
	if !reflect.DeepEqual(env, baseEnv) {
		t.Fatalf("expected BaseEnv returned unchanged on fallback, got %v", env)
	}

	// Configured (env file present) but missing private key -> clear error, no leak.
	brokenDir := t.TempDir()
	envPath := filepath.Join(brokenDir, "github-app.env")
	if err := os.WriteFile(envPath, []byte("BSQ_GH_APP_ID=12345\nBSQ_GH_APP_INSTALLATION_ID=67890\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = GHCommandEnv(context.Background(), GHExecOptions{
		BaseEnv: []string{
			"BSQ_GH_APP_CONFIG_DIR=" + brokenDir,
		},
	})
	if err == nil {
		t.Fatal("expected error when GitHub App is partially configured without private key")
	}

	// Token mint failure -> error never leaks token/key material.
	ts := &stubRoleTokenSource{err: errors.New("upstream 502")}
	_, usedApp, err = GHCommandEnv(context.Background(), GHExecOptions{
		BaseEnv:     baseEnv,
		TokenSource: ts,
	})
	if err == nil || !usedApp {
		t.Fatalf("expected error with usedApp=true, got usedApp=%v err=%v", usedApp, err)
	}
}

func TestRunGHOutput_ExtractsRepoFlagAndCapturesOutput(t *testing.T) {
	t.Parallel()
	binDir := t.TempDir()
	fakeGH := writeFakeGHBinary(t, binDir)
	ts := &stubRoleTokenSource{token: "ghs_output_token"}

	out, err := RunGHOutput(context.Background(), GHExecOptions{
		GHBin:       fakeGH,
		BaseEnv:     []string{"PATH=" + os.Getenv("PATH")},
		TokenSource: ts,
	}, "pr", "view", "-R", "gofastercloud/bordersquirrel", "204")
	if err != nil {
		t.Fatalf("RunGHOutput failed: %v", err)
	}
	if !reflect.DeepEqual(ts.lastRepo, []string{"bordersquirrel"}) {
		t.Fatalf("expected -R owner/repo to extract repo name, got %v", ts.lastRepo)
	}
	if !strings.Contains(string(out), "GH_TOKEN=ghs_output_token\n") {
		t.Fatalf("unexpected RunGHOutput stdout:\n%s", string(out))
	}
}

func TestSharedGHAppTokenSource_CachesAcrossCalls(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	cfgDir := t.TempDir()
	pemPath := filepath.Join(cfgDir, "github-app.pem")
	if err := os.WriteFile(pemPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	envContent := "BSQ_GH_APP_ID=112233\nBSQ_GH_APP_INSTALLATION_ID=998877\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "github-app.env"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}

	baseEnv := []string{"BSQ_GH_APP_CONFIG_DIR=" + cfgDir}
	getenv := envLookupFrom(baseEnv, nil)

	src1, ok, err := SharedGHAppTokenSource(getenv)
	if err != nil || !ok || src1 == nil {
		t.Fatalf("SharedGHAppTokenSource(1) failed: ok=%v err=%v", ok, err)
	}
	src2, ok, err := SharedGHAppTokenSource(getenv)
	if err != nil || !ok || src2 != src1 {
		t.Fatalf("SharedGHAppTokenSource(2) did not return cached instance: ok=%v same=%v err=%v", ok, src2 == src1, err)
	}

	var mintCalls atomic.Int32
	src1.mu.Lock()
	src1.mint = func(_ context.Context, _ GHAppConfig, _ GHAppTokenRequest) (GHInstallationToken, error) {
		mintCalls.Add(1)
		return GHInstallationToken{
			Token:     "ghs_cached_token_from_server",
			ExpiresAt: time.Now().Add(1 * time.Hour),
		}, nil
	}
	src1.mu.Unlock()

	for i := 0; i < 2; i++ {
		env, usedApp, err := GHCommandEnv(context.Background(), GHExecOptions{
			BaseEnv: baseEnv,
			Role:    "cto",
			Repos:   []string{"bordersquirrel"},
		})
		if err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
		if !usedApp {
			t.Fatalf("call %d expected usedApp=true", i)
		}
		found := false
		for _, entry := range env {
			if entry == "GH_TOKEN=ghs_cached_token_from_server" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("call %d missing minted GH_TOKEN in env", i)
		}
	}
	if got := mintCalls.Load(); got != 1 {
		t.Fatalf("expected 1 mint call due to process-wide cache, got %d", got)
	}
}

func TestRunGitCredential_ProtocolsHostsInjectionAndNoOps(t *testing.T) {
	t.Parallel()
	ts := &stubRoleTokenSource{token: "ghs_git_cred_token"}

	// 1. Happy path: github.com https with path=owner/repo.git
	var out bytes.Buffer
	in := strings.NewReader("protocol=https\nhost=github.com\npath=gofastercloud/bordersquirrel.git\n\n")
	if err := RunGitCredential(context.Background(), GitCredentialOptions{TokenSource: ts, Role: "builder"}, "get", in, &out); err != nil {
		t.Fatalf("RunGitCredential get failed: %v", err)
	}
	want := "protocol=https\nhost=github.com\nusername=x-access-token\npassword=ghs_git_cred_token\n"
	if out.String() != want {
		t.Fatalf("got credential output:\n%q\nwant:\n%q", out.String(), want)
	}
	if !reflect.DeepEqual(ts.lastRepo, []string{"bordersquirrel"}) {
		t.Fatalf("expected repo extracted from path, got %v", ts.lastRepo)
	}

	// 2. Non-github.com host -> silent empty output, nil error
	out.Reset()
	in = strings.NewReader("protocol=https\nhost=gitlab.com\npath=org/proj.git\n\n")
	if err := RunGitCredential(context.Background(), GitCredentialOptions{TokenSource: ts}, "get", in, &out); err != nil {
		t.Fatalf("non-github host returned error: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected empty output for non-github host, got %q", out.String())
	}

	// 3. Unconfigured GitHub App -> silent empty output, nil error
	out.Reset()
	in = strings.NewReader("protocol=https\nhost=github.com\n\n")
	if err := RunGitCredential(context.Background(), GitCredentialOptions{
		BaseEnv: []string{"BSQ_GH_APP_CONFIG_DIR=" + t.TempDir()},
	}, "get", in, &out); err != nil {
		t.Fatalf("unconfigured git-credential returned error: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected empty output when unconfigured, got %q", out.String())
	}

	// 4. store and erase are no-ops
	for _, op := range []string{"store", "erase"} {
		out.Reset()
		if err := RunGitCredential(context.Background(), GitCredentialOptions{TokenSource: ts}, op, strings.NewReader("host=github.com\n\n"), &out); err != nil {
			t.Fatalf("%s returned error: %v", op, err)
		}
		if out.Len() != 0 {
			t.Fatalf("%s wrote unexpected output %q", op, out.String())
		}
	}

	// 5. CRLF injection rejected
	for _, payload := range []string{
		"protocol=https\nhost=github.com\r\n\n",
		"protocol=https\revil=1\nhost=github.com\n\n",
		"protocol=https\nhost=github.com\npath=owner/repo\r\n\n",
	} {
		out.Reset()
		if err := RunGitCredential(context.Background(), GitCredentialOptions{TokenSource: ts}, "get", strings.NewReader(payload), &out); err == nil {
			t.Fatalf("expected CRLF injection error for payload %q", payload)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty output on rejected payload, got %q", out.String())
		}
	}
}
