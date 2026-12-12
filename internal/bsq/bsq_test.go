package bsq

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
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
