package gh

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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

func TestParseRSAPrivateKeyPEM(t *testing.T) {
	t.Parallel()
	key, pkcs1, pkcs8 := generateTestRSAKeyPair(t)

	parsed1, err := ParseRSAPrivateKeyPEM(pkcs1)
	if err != nil {
		t.Fatalf("PKCS#1 parse failed: %v", err)
	}
	if parsed1.N.Cmp(key.N) != 0 {
		t.Fatal("PKCS#1 parsed modulus mismatch")
	}

	parsed8, err := ParseRSAPrivateKeyPEM(pkcs8)
	if err != nil {
		t.Fatalf("PKCS#8 parse failed: %v", err)
	}
	if parsed8.N.Cmp(key.N) != 0 {
		t.Fatal("PKCS#8 parsed modulus mismatch")
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecBytes, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecBytes})
	if _, err := ParseRSAPrivateKeyPEM(ecPEM); err == nil {
		t.Fatal("expected error for non-RSA ECDSA key")
	}

	if _, err := ParseRSAPrivateKeyPEM([]byte("not a pem")); err == nil {
		t.Fatal("expected error for invalid PEM")
	}
	if _, err := ParseRSAPrivateKeyPEM(nil); err == nil {
		t.Fatal("expected error for empty PEM")
	}
}

func TestSignGHAppJWT(t *testing.T) {
	t.Parallel()
	key, _, _ := generateTestRSAKeyPair(t)
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)

	jwt, err := SignGHAppJWT("123456", key, now)
	if err != nil {
		t.Fatalf("SignGHAppJWT failed: %v", err)
	}

	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT parts = %d, want 3", len(parts))
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var hdr map[string]string
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if hdr["alg"] != "RS256" || hdr["typ"] != "JWT" {
		t.Fatalf("unexpected header: %v", hdr)
	}

	claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(claimsBytes, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Iss != "123456" {
		t.Fatalf("iss = %q, want 123456", claims.Iss)
	}
	if claims.Iat != now.Add(-60*time.Second).Unix() {
		t.Fatalf("iat = %d, want %d", claims.Iat, now.Add(-60*time.Second).Unix())
	}
	if claims.Exp != now.Add(9*time.Minute).Unix() {
		t.Fatalf("exp = %d, want %d", claims.Exp, now.Add(9*time.Minute).Unix())
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sigBytes); err != nil {
		t.Fatalf("RS256 signature verification failed: %v", err)
	}

	if _, err := SignGHAppJWT("", key, now); err == nil {
		t.Fatal("expected error for empty appID")
	}
	if _, err := SignGHAppJWT("123", nil, now); err == nil {
		t.Fatal("expected error for nil key")
	}
}

func TestMintGHInstallationToken(t *testing.T) {
	t.Parallel()
	key, pkcs1, _ := generateTestRSAKeyPair(t)
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)

	t.Run("success_and_headers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				t.Fatalf("method = %s, want POST", r.Method)
			}
			if r.URL.Path != "/app/installations/998877/access_tokens" {
				t.Fatalf("path = %s, want /app/installations/998877/access_tokens", r.URL.Path)
			}
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				t.Fatalf("Accept = %q", r.Header.Get("Accept"))
			}
			if r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
				t.Fatalf("X-GitHub-Api-Version = %q", r.Header.Get("X-GitHub-Api-Version"))
			}
			if r.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("Content-Type = %q", r.Header.Get("Content-Type"))
			}
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Bearer ") {
				t.Fatalf("Authorization = %q", auth)
			}
			jwt := strings.TrimPrefix(auth, "Bearer ")
			parts := strings.Split(jwt, ".")
			if len(parts) != 3 {
				t.Fatalf("invalid JWT in Authorization header")
			}
			sig, err := base64.RawURLEncoding.DecodeString(parts[2])
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
				t.Fatalf("invalid JWT signature from server view: %v", err)
			}

			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			var gotReq GHAppTokenRequest
			if err := json.Unmarshal(body, &gotReq); err != nil {
				t.Fatalf("unmarshal req body: %v", err)
			}
			if !reflect.DeepEqual(gotReq.Repositories, []string{"FlightDeck"}) {
				t.Fatalf("repositories = %v", gotReq.Repositories)
			}
			if !reflect.DeepEqual(gotReq.Permissions, RolePermissions("builder")) {
				t.Fatalf("permissions = %v", gotReq.Permissions)
			}

			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":        "ghs_test_token_123",
				"expires_at":   expires.Format(time.RFC3339),
				"permissions":  RolePermissions("builder"),
				"repositories": []map[string]string{{"name": "FlightDeck"}},
			})
		}))
		defer srv.Close()

		tok, err := MintGHInstallationToken(context.Background(), GHAppConfig{
			AppID:          "4242",
			InstallationID: "998877",
			PrivateKeyPEM:  pkcs1,
			APIBaseURL:     srv.URL,
			Now:            func() time.Time { return now },
		}, GHAppTokenRequest{
			Repositories: []string{"FlightDeck"},
			Permissions:  RolePermissions("builder"),
		})
		if err != nil {
			t.Fatalf("MintGHInstallationToken failed: %v", err)
		}
		if tok.Token != "ghs_test_token_123" {
			t.Fatalf("Token = %q, want ghs_test_token_123", tok.Token)
		}
		if !tok.ExpiresAt.Equal(expires) {
			t.Fatalf("ExpiresAt = %v, want %v", tok.ExpiresAt, expires)
		}
		if !reflect.DeepEqual(tok.Repositories, []string{"FlightDeck"}) {
			t.Fatalf("Repositories = %v, want [FlightDeck]", tok.Repositories)
		}
	})

	t.Run("http_error_statuses", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"denied"}`))
			}))
			_, err := MintGHInstallationToken(context.Background(), GHAppConfig{
				AppID:          "4242",
				InstallationID: "998877",
				PrivateKeyPEM:  pkcs1,
				APIBaseURL:     srv.URL,
			}, GHAppTokenRequest{})
			srv.Close()
			if err == nil {
				t.Fatalf("expected error for HTTP %d", status)
			}
		}
	})

	t.Run("key_file_permissions", func(t *testing.T) {
		dir := t.TempDir()
		badKey := filepath.Join(dir, "bad.pem")
		if err := os.WriteFile(badKey, pkcs1, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := MintGHInstallationToken(context.Background(), GHAppConfig{
			AppID:          "4242",
			InstallationID: "998877",
			PrivateKeyPath: badKey,
		}, GHAppTokenRequest{})
		if err == nil || !strings.Contains(err.Error(), "overly permissive") {
			t.Fatalf("expected overly permissive mode error, got %v", err)
		}

		goodKey := filepath.Join(dir, "good.pem")
		if err := os.WriteFile(goodKey, pkcs1, 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(GHInstallationToken{
				Token:     "ghs_from_file",
				ExpiresAt: expires,
			})
		}))
		defer srv.Close()

		tok, err := MintGHInstallationToken(context.Background(), GHAppConfig{
			AppID:          "4242",
			InstallationID: "998877",
			PrivateKeyPath: goodKey,
			APIBaseURL:     srv.URL,
		}, GHAppTokenRequest{})
		if err != nil {
			t.Fatalf("expected 0600 key file to succeed, got %v", err)
		}
		if tok.Token != "ghs_from_file" {
			t.Fatalf("Token = %q, want ghs_from_file", tok.Token)
		}
	})
}

func TestRolePermissions(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]string{
		"builder": {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
		"cto":     {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
		"critic":  {"contents": "read", "pull_requests": "read", "checks": "read"},
		"pm":      {"issues": "write", "pull_requests": "read", "contents": "read"},
		"cos":     {"pull_requests": "read", "contents": "read", "issues": "read"},
		"watch":   {"contents": "read", "pull_requests": "write", "issues": "write", "checks": "read", "statuses": "read"},
		"mq":      {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
	}
	for role, want := range cases {
		if got := RolePermissions(role); !reflect.DeepEqual(got, want) {
			t.Fatalf("RolePermissions(%q) = %v, want %v", role, got, want)
		}
	}
	if got := RolePermissions(" CRITIC "); !reflect.DeepEqual(got, cases["critic"]) {
		t.Fatalf("RolePermissions(\" CRITIC \") = %v", got)
	}
	if got := RolePermissions("unknown"); got != nil {
		t.Fatalf("RolePermissions(unknown) = %v, want nil", got)
	}
}

func TestResolveGHAppConfig(t *testing.T) {
	t.Parallel()
	_, pkcs1, _ := generateTestRSAKeyPair(t)

	t.Run("unconfigured_returns_false_nil", func(t *testing.T) {
		home := t.TempDir()
		cfg, ok, err := ResolveGHAppConfig("", func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		})
		if err != nil || ok || cfg.AppID != "" {
			t.Fatalf("got (%+v, %v, %v), want (zero, false, nil)", cfg, ok, err)
		}
	})

	t.Run("env_and_sibling_pem_0600", func(t *testing.T) {
		xdg := t.TempDir()
		cfgDir := filepath.Join(xdg, "bsq")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		envPath := filepath.Join(cfgDir, "github-app.env")
		pemPath := filepath.Join(cfgDir, "github-app.pem")
		if err := os.WriteFile(envPath, []byte("APP_ID=11111\nINSTALLATION_ID=22222\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pemPath, pkcs1, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, ok, err := ResolveGHAppConfig("", func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return xdg
			}
			return ""
		})
		if err != nil || !ok {
			t.Fatalf("got (%+v, %v, %v), want ok=true", cfg, ok, err)
		}
		if cfg.AppID != "11111" || cfg.InstallationID != "22222" || cfg.PrivateKeyPath != pemPath || cfg.APIBaseURL != defaultGHAPIBaseURL {
			t.Fatalf("unexpected cfg: %+v", cfg)
		}
	})

	t.Run("rejects_permissive_env_and_pem_modes", func(t *testing.T) {
		cfgDir := t.TempDir()
		envPath := filepath.Join(cfgDir, "github-app.env")
		pemPath := filepath.Join(cfgDir, "github-app.pem")
		if err := os.WriteFile(envPath, []byte("BSQ_GH_APP_ID=1\nBSQ_GH_APP_INSTALLATION_ID=2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pemPath, pkcs1, 0o600); err != nil {
			t.Fatal(err)
		}
		getenv := func(k string) string {
			if k == bsq.EnvGHAppConfigDir {
				return cfgDir
			}
			return ""
		}
		_, _, err := ResolveGHAppConfig("", getenv)
		if err == nil || !strings.Contains(err.Error(), "chmod 0600") {
			t.Fatalf("expected chmod 0600 error for env file, got %v", err)
		}

		if err := os.Chmod(envPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(pemPath, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = ResolveGHAppConfig("", getenv)
		if err == nil || !strings.Contains(err.Error(), "chmod 0600") {
			t.Fatalf("expected chmod 0600 error for pem file, got %v", err)
		}
	})

	t.Run("partial_config_returns_error", func(t *testing.T) {
		cfgDir := t.TempDir()
		_, _, err := ResolveGHAppConfig("", func(k string) string {
			switch k {
			case bsq.EnvGHAppConfigDir:
				return cfgDir
			case bsq.EnvGHAppID:
				return "123"
			default:
				return ""
			}
		})
		if err == nil || !strings.Contains(err.Error(), "partially configured") {
			t.Fatalf("expected partially configured error, got %v", err)
		}
	})
}

func TestGHAppTokenSource_CachingRefreshAndConcurrency(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	var mintCalls atomic.Int32

	ts := NewGHAppTokenSource(GHAppConfig{
		Now: func() time.Time { return now },
	})
	ts.mint = func(_ context.Context, _ GHAppConfig, req GHAppTokenRequest) (GHInstallationToken, error) {
		n := mintCalls.Add(1)
		return GHInstallationToken{
			Token:     "ghs_tok_" + strings.Join(req.Repositories, "_") + "_" + string(rune('0'+n)),
			ExpiresAt: now.Add(1 * time.Hour),
		}, nil
	}

	// Concurrent calls for the same (role, repos) should share one cached token.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := ts.TokenFor(context.Background(), "mq", "FlightDeck")
			if err != nil || !strings.HasPrefix(tok, "ghs_tok_FlightDeck_") {
				t.Errorf("unexpected token %q err=%v", tok, err)
			}
		}()
	}
	wg.Wait()
	if got := mintCalls.Load(); got != 1 {
		t.Fatalf("mintCalls = %d, want 1", got)
	}

	// Different role or repo mints a separate token.
	if _, err := ts.TokenFor(context.Background(), "cos", "FlightDeck"); err != nil {
		t.Fatal(err)
	}
	if got := mintCalls.Load(); got != 2 {
		t.Fatalf("mintCalls after cos = %d, want 2", got)
	}

	// Within 5m of expiry -> refreshes automatically.
	now = now.Add(56 * time.Minute)
	if _, err := ts.TokenFor(context.Background(), "mq", "FlightDeck"); err != nil {
		t.Fatal(err)
	}
	if got := mintCalls.Load(); got != 3 {
		t.Fatalf("mintCalls after refresh = %d, want 3", got)
	}
}
