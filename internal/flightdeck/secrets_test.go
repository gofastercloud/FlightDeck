package flightdeck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSecretEnvPathAndSanitisation(t *testing.T) {
	runtimeDir := t.TempDir()
	getenv := func(k string) string {
		if k == "XDG_RUNTIME_DIR" {
			return runtimeDir
		}
		return ""
	}

	for _, bad := range []string{"", "   ", ".", "..", "../foo", "a/b", `a\b`, "sess\x00id"} {
		if _, err := SecretEnvPath(bad, getenv); err == nil {
			t.Fatalf("expected error for invalid session %q", bad)
		}
	}

	if _, err := SecretEnvPath("FD-Test", func(string) string { return "" }); err == nil {
		t.Fatal("expected error when XDG_RUNTIME_DIR is unset")
	}

	// Default resolves to bsq path when neither exists.
	got, err := SecretEnvPath("FD-Test", getenv)
	if err != nil {
		t.Fatalf("SecretEnvPath error: %v", err)
	}
	wantBSQ := filepath.Join(runtimeDir, "bsq", "secrets", "FD-Test.env")
	if got != wantBSQ {
		t.Fatalf("got %q, want %q", got, wantBSQ)
	}

	// Falls back to legacy flightdeck path when bsq path is absent and legacy exists.
	legacyDir := filepath.Join(runtimeDir, "flightdeck", "secrets")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantLegacy := filepath.Join(legacyDir, "FD-Test.env")
	if err := os.WriteFile(wantLegacy, []byte("API_KEY=legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = SecretEnvPath("FD-Test", getenv)
	if err != nil {
		t.Fatalf("SecretEnvPath legacy fallback error: %v", err)
	}
	if got != wantLegacy {
		t.Fatalf("got %q, want legacy %q", got, wantLegacy)
	}

	// Prefers bsq path when both exist.
	bsqDir := filepath.Join(runtimeDir, "bsq", "secrets")
	if err := os.MkdirAll(bsqDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantBSQ, []byte("API_KEY=bsq\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = SecretEnvPath("FD-Test", getenv)
	if err != nil {
		t.Fatalf("SecretEnvPath bsq priority error: %v", err)
	}
	if got != wantBSQ {
		t.Fatalf("got %q, want bsq %q", got, wantBSQ)
	}
}

func TestLoadSecretEnvSecurityChecks(t *testing.T) {
	dir := t.TempDir()

	// Rejects 0644 permissions without leaking secret value.
	permPath := filepath.Join(dir, "badperm.env")
	if err := os.WriteFile(permPath, []byte("SECRET_TOKEN=super-secret-value\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecretEnv(permPath); err == nil {
		t.Fatal("expected error for 0644 permissions")
	} else if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("error leaked secret content: %v", err)
	}

	// Rejects symlinks.
	targetPath := filepath.Join(dir, "real.env")
	if err := os.WriteFile(targetPath, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.env")
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecretEnv(linkPath); err == nil {
		t.Fatal("expected error for symlink secret file")
	}

	// Rejects directory (non-regular file).
	subDir := filepath.Join(dir, "dir.env")
	if err := os.Mkdir(subDir, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecretEnv(subDir); err == nil {
		t.Fatal("expected error for directory secret path")
	}

	// Rejects invalid env var names.
	badKeyPath := filepath.Join(dir, "badkey.env")
	if err := os.WriteFile(badKeyPath, []byte("123BAD=val\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecretEnv(badKeyPath); err == nil {
		t.Fatal("expected error for invalid env var name")
	}
}

func TestLoadSecretEnvParseApplyRedactionAndScrub(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "valid.env")
	content := strings.Join([]string{
		"# comment line",
		"",
		"export ANTHROPIC_API_KEY=\"sk-ant-12345\"",
		"OPENAI_API_KEY='sk-open-67890'",
		"PLAIN_TOKEN=plain-value",
		"ESCAPED=\"line1\\nline2\"",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	bundle, err := LoadSessionSecrets("ignored", path, nil)
	if err != nil {
		t.Fatalf("LoadSessionSecrets error: %v", err)
	}
	if bundle.Len() != 4 {
		t.Fatalf("Len() = %d, want 4", bundle.Len())
	}

	// Verify redaction in String, GoString, and JSON.
	for _, rendered := range []string{bundle.String(), fmt.Sprintf("%#v", bundle)} {
		if strings.Contains(rendered, "sk-ant-12345") || strings.Contains(rendered, "plain-value") {
			t.Fatalf("redacted output leaked secret: %s", rendered)
		}
		if !strings.Contains(rendered, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] in %s", rendered)
		}
	}
	jsonBytes, err := json.Marshal(bundle)
	if err != nil {
		t.Fatalf("MarshalJSON error: %v", err)
	}
	if strings.Contains(string(jsonBytes), "sk-ant-12345") || !strings.Contains(string(jsonBytes), "[REDACTED]") {
		t.Fatalf("JSON leaked or missing redaction: %s", string(jsonBytes))
	}

	// Verify ApplyToEnv overrides existing keys and appends new keys.
	base := []string{"PATH=/usr/bin", "PLAIN_TOKEN=old-value", "KEEP=yes"}
	merged := bundle.ApplyToEnv(base)
	want := []string{
		"PATH=/usr/bin",
		"PLAIN_TOKEN=plain-value",
		"KEEP=yes",
		"ANTHROPIC_API_KEY=sk-ant-12345",
		"ESCAPED=line1\nline2",
		"OPENAI_API_KEY=sk-open-67890",
	}
	if !slices.Equal(merged, want) {
		t.Fatalf("ApplyToEnv = %v, want %v", merged, want)
	}

	// Keep a reference to an internal buffer to verify Scrub zeroes it.
	rawRef := bundle.entries["ANTHROPIC_API_KEY"]
	if err := bundle.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	for i, b := range rawRef {
		if b != 0 {
			t.Fatalf("byte %d not zeroed after Close/Scrub: %d", i, b)
		}
	}
	if bundle.Len() != 0 {
		t.Fatalf("Len() after Close = %d, want 0", bundle.Len())
	}
	afterScrub := bundle.ApplyToEnv(base)
	if !slices.Equal(afterScrub, base) {
		t.Fatalf("ApplyToEnv after Scrub = %v, want %v", afterScrub, base)
	}
}
