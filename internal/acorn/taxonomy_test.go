package acorn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTierDefaultsAndValidation(t *testing.T) {
	tmp := t.TempDir()
	xdg := filepath.Join(tmp, "xdg")
	userDir := filepath.Join(xdg, "bsq", "acorns")

	writeCartridge(t, filepath.Join(userDir, "custom-default"), `{"name":"custom-default"}`)
	writeCartridge(t, filepath.Join(userDir, "custom-tier2"), `{"name":"custom-tier2","tier":2}`)
	writeCartridge(t, filepath.Join(userDir, "invalid-tier0"), `{"name":"invalid-tier0","tier":5}`)

	opts := LoadOptions{XDGConfigHome: xdg}

	a, err := Load("custom-default", opts)
	if err != nil {
		t.Fatalf("Load(custom-default) error = %v", err)
	}
	if a.Manifest.Tier != TierCustom {
		t.Errorf("user default tier = %d, want %d", a.Manifest.Tier, TierCustom)
	}

	b, err := Load("custom-tier2", opts)
	if err != nil {
		t.Fatalf("Load(custom-tier2) error = %v", err)
	}
	if b.Manifest.Tier != TierBusiness {
		t.Errorf("explicit tier = %d, want %d", b.Manifest.Tier, TierBusiness)
	}

	if _, err := Load("invalid-tier0", opts); err == nil || !strings.Contains(err.Error(), "invalid tier") {
		t.Fatalf("expected invalid tier error, got %v", err)
	}

	builtinSec, err := Load("security", LoadOptions{XDGConfigHome: t.TempDir()})
	if err != nil {
		t.Fatalf("Load(security) error = %v", err)
	}
	if builtinSec.Manifest.Tier != TierCore {
		t.Errorf("security tier = %d, want %d", builtinSec.Manifest.Tier, TierCore)
	}

	for _, tier3Name := range []string{"press", "studio"} {
		a3, err := Load(tier3Name, LoadOptions{XDGConfigHome: t.TempDir()})
		if err != nil {
			t.Fatalf("Load(%q) error = %v", tier3Name, err)
		}
		if a3.Manifest.Tier != TierExternal {
			t.Errorf("%s tier = %d, want %d", tier3Name, a3.Manifest.Tier, TierExternal)
		}
	}
}

func TestResolveAliasAndExactOverridePrecedence(t *testing.T) {
	cases := []struct {
		in   string
		want string
		dep  bool
	}{
		{"threat-model", "security", true},
		{"software-architect", "architect", true},
		{"web-agency", "web-designer", true},
		{"hostmaster", "web-designer", true},
		{"security", "security", false},
		{"qa-engineer", "qa-engineer", false},
	}
	for _, tc := range cases {
		got, dep := ResolveAlias(tc.in)
		if got != tc.want || dep != tc.dep {
			t.Errorf("ResolveAlias(%q) = (%q, %v), want (%q, %v)", tc.in, got, dep, tc.want, tc.dep)
		}
	}

	// Deprecated alias resolves to canonical built-in with LoadedViaAlias set.
	opts := LoadOptions{XDGConfigHome: t.TempDir()}
	sec, err := Load("threat-model", opts)
	if err != nil {
		t.Fatalf("Load(threat-model) error = %v", err)
	}
	if sec.Manifest.Name != "security" || sec.LoadedViaAlias != "threat-model" {
		t.Errorf("got Name=%q LoadedViaAlias=%q, want security / threat-model", sec.Manifest.Name, sec.LoadedViaAlias)
	}

	// Exact user-tier override under the legacy name wins over alias resolution.
	xdg := t.TempDir()
	writeCartridge(t, filepath.Join(xdg, "bsq", "acorns", "threat-model"), `{"name":"threat-model","version":"user-exact"}`)
	exact, err := Load("threat-model", LoadOptions{XDGConfigHome: xdg})
	if err != nil {
		t.Fatalf("Load(exact user threat-model) error = %v", err)
	}
	if exact.Source != SourceUser || exact.Manifest.Version != "user-exact" || exact.LoadedViaAlias != "" {
		t.Errorf("expected exact user override, got Source=%q Version=%q LoadedViaAlias=%q", exact.Source, exact.Manifest.Version, exact.LoadedViaAlias)
	}
}

func TestCheckWebDesignerConsolidation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><html lang=\"en\"><head><title>Home</title><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"></head><body><main><h1>Hi</h1></main></body></html>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "posts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "posts", "hello.md"), []byte("---\ntitle: Hello\ndate: 2026-12-11\n---\n# Hello\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ac, err := Load("web-designer", LoadOptions{})
	if err != nil {
		t.Fatalf("Load web-designer error = %v", err)
	}
	rep, err := RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil {
		t.Fatalf("RunVerifier web-designer error = %v", err)
	}
	if !rep.Passed || rep.FilesChecked < 2 {
		t.Fatalf("expected passing report with >=2 files, got %+v", rep)
	}

	// Introduce a broken post (missing date) and verify web-designer fails.
	if err := os.WriteFile(filepath.Join(dir, "posts", "bad.md"), []byte("---\ntitle: Bad\n---\n# Bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	failRep, err := RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil {
		t.Fatalf("RunVerifier web-designer fail case error = %v", err)
	}
	if failRep.Passed || len(failRep.Findings) == 0 {
		t.Fatalf("expected failing report, got %+v", failRep)
	}
}

func TestCheckQAEngineer(t *testing.T) {
	ac, err := Load("qa-engineer", LoadOptions{})
	if err != nil {
		t.Fatalf("Load qa-engineer error = %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package app\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || !rep.Passed || len(rep.Findings) != 0 {
		t.Fatalf("expected pass, got rep=%+v err=%v", rep, err)
	}

	// Unreferenced skip fails; referenced skip passes.
	if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package app\nimport \"testing\"\nfunc TestSkip(t *testing.T) {\n\tt.Skip(\"flaky\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || rep.Passed || len(rep.Findings) != 1 {
		t.Fatalf("expected 1 finding for unreferenced skip, got rep=%+v err=%v", rep, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package app\nimport \"testing\"\nfunc TestSkipRef(t *testing.T) {\n\tt.Skip(\"tracked in #230\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || !rep.Passed || len(rep.Findings) != 0 {
		t.Fatalf("expected pass for referenced skip, got rep=%+v err=%v", rep, err)
	}
}

func TestCheckTechnicalWriter(t *testing.T) {
	ac, err := Load("technical-writer", LoadOptions{})
	if err != nil {
		t.Fatalf("Load technical-writer error = %v", err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "guide.md"), []byte("# Guide\n\nSee [README](../README.md).\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# App\n\n```sh\necho hi\n```\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || !rep.Passed || len(rep.Findings) != 0 {
		t.Fatalf("expected pass, got rep=%+v err=%v", rep, err)
	}

	// Broken link + unclosed fence.
	if err := os.WriteFile(filepath.Join(dir, "docs", "bad.md"), []byte("# \n\nSee [missing](./nope.md).\n\n```go\nfunc f() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || rep.Passed || len(rep.Findings) != 3 {
		t.Fatalf("expected 3 findings, got rep=%+v err=%v", rep, err)
	}
}

func TestCheckProof(t *testing.T) {
	ac, err := Load("proof", LoadOptions{})
	if err != nil {
		t.Fatalf("Load proof error = %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Theorem.lean"), []byte("-- sorry in comment is ok\ntheorem id (n : Nat) : n = n := rfl\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || !rep.Passed || len(rep.Findings) != 0 {
		t.Fatalf("expected pass, got rep=%+v err=%v", rep, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "Theorem.lean"), []byte("theorem todo (n : Nat) : n = n := by\n  sorry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = RunVerifier(dir, ac.Manifest.Verify, VerifierOptions{})
	if err != nil || rep.Passed || len(rep.Findings) != 1 {
		t.Fatalf("expected 1 finding for sorry, got rep=%+v err=%v", rep, err)
	}
}
