package bsq

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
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
}
