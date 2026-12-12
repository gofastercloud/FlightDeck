package standards

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoaderMonotonicPrecedenceAndContainment(t *testing.T) {
	orgDir := t.TempDir()
	repoDir := t.TempDir()
	xdgDir := t.TempDir()

	writeTestFile(t, filepath.Join(orgDir, "standards.md"), "Org rule 1")
	writeTestFile(t, filepath.Join(repoDir, ".bsq", "standards.md"), "Repo rule 1")
	writeTestFile(t, filepath.Join(xdgDir, "bsq", "standards.md"), "User rule 1")

	res, err := LoadCodingStandards(LoadOptions{
		Workdir:       repoDir,
		OrgPackDir:    orgDir,
		XDGConfigHome: xdgDir,
		Builtin:       "Builtin rule 1",
	})
	if err != nil {
		t.Fatalf("LoadCodingStandards failed: %v", err)
	}
	if res.Kind != "coding" {
		t.Fatalf("expected kind coding, got %q", res.Kind)
	}
	if len(res.Layers) != 4 {
		t.Fatalf("expected 4 layers, got %d", len(res.Layers))
	}
	wantOrder := []Tier{TierOrg, TierRepo, TierUser, TierBuiltin}
	for i, want := range wantOrder {
		if res.Layers[i].Tier != want {
			t.Fatalf("layer %d: expected %s, got %s", i, want, res.Layers[i].Tier)
		}
	}

	orgIdx := strings.Index(res.Merged, "## Tier 1: Organisation Standards (Mandatory — Cannot Be Overridden)")
	repoIdx := strings.Index(res.Merged, "## Tier 2: Repository Standards")
	userIdx := strings.Index(res.Merged, "## Tier 3: User Standards")
	builtinIdx := strings.Index(res.Merged, "## Tier 4: Built-in Defaults (Additive Only)")
	if !(orgIdx >= 0 && orgIdx < repoIdx && repoIdx < userIdx && userIdx < builtinIdx) {
		t.Fatalf("unexpected merged precedence order:\n%s", res.Merged)
	}

	// Publishing fallback to bible/style-sheet.md when .bsq/publishing-standards.md is absent.
	writeTestFile(t, filepath.Join(repoDir, "bible", "style-sheet.md"), "Bible style sheet")
	pubRes, err := LoadPublishingStandards(LoadOptions{Workdir: repoDir})
	if err != nil {
		t.Fatalf("LoadPublishingStandards failed: %v", err)
	}
	if len(pubRes.Layers) != 1 || pubRes.Layers[0].Content != "Bible style sheet" {
		t.Fatalf("expected bible/style-sheet.md fallback, got %+v", pubRes.Layers)
	}

	// Symlink escape rejection.
	outsideFile := filepath.Join(t.TempDir(), "secret.md")
	writeTestFile(t, outsideFile, "escaped")
	escapeOrg := t.TempDir()
	if err := os.Symlink(outsideFile, filepath.Join(escapeOrg, "standards.md")); err != nil {
		t.Skipf("symlink not supported (#281): %v", err)
	}
	if _, err := LoadCodingStandards(LoadOptions{OrgPackDir: escapeOrg}); err == nil {
		t.Fatal("expected symlink escape error for org tier")
	}

	// Oversize layer (>64 KiB) rejection.
	bigRepo := t.TempDir()
	writeTestFile(t, filepath.Join(bigRepo, ".bsq", "standards.md"), strings.Repeat("a", MaxLayerBytes+1))
	if _, err := LoadCodingStandards(LoadOptions{Workdir: bigRepo}); err == nil {
		t.Fatal("expected max size error")
	}

	// Invalid UTF-8 rejection.
	badUTF8Repo := t.TempDir()
	writeTestFile(t, filepath.Join(badUTF8Repo, ".bsq", "standards.md"), string([]byte{0xff, 0xfe, 0xfd}))
	if _, err := LoadCodingStandards(LoadOptions{Workdir: badUTF8Repo}); err == nil {
		t.Fatal("expected invalid UTF-8 error")
	}
}

func TestNormaliseMode(t *testing.T) {
	cases := []struct {
		in      Mode
		want    Mode
		wantErr bool
	}{
		{"", ModeAuto, false},
		{" AUTO ", ModeAuto, false},
		{"code", ModeCode, false},
		{"Publishing", ModePublishing, false},
		{"bogus", "", true},
	}
	for _, tc := range cases {
		got, err := NormaliseMode(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("NormaliseMode(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("NormaliseMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMonotonicMergeHelpers(t *testing.T) {
	mergedStrings := MergeMonotonicStrings([]string{" secrets/**", "*.pem", ""}, []string{"*.pem", "vendor/**"})
	wantStrings := []string{"secrets/**", "*.pem", "vendor/**"}
	if !reflect.DeepEqual(mergedStrings, wantStrings) {
		t.Fatalf("MergeMonotonicStrings = %v, want %v", mergedStrings, wantStrings)
	}

	if got := MergeRubricSections("## Org", "", "## Repo", "Repo only"); got != "Repo only" {
		t.Fatalf("MergeRubricSections(repo only) = %q", got)
	}
	if got := MergeRubricSections("## Org", "Org only", "## Repo", ""); got != "## Org\nOrg only" {
		t.Fatalf("MergeRubricSections(org only) = %q", got)
	}
	both := MergeRubricSections("## Org", "Org rule", "## Repo", "Repo rule")
	if both != "## Org\nOrg rule\n\n## Repo\nRepo rule" {
		t.Fatalf("MergeRubricSections(both) = %q", both)
	}

	type testLinter struct {
		Name     string
		Command  string
		Severity string
	}
	org := []testLinter{
		{Name: "sec", Command: "gosec ./...", Severity: "blocking"},
		{Name: "lint", Command: "golangci-lint run", Severity: "advisory"},
	}
	repo := []testLinter{
		{Name: "sec", Command: "true", Severity: "advisory"},
		{Name: "lint", Command: "custom", Severity: "blocking"},
		{Name: "extra", Command: "go vet ./...", Severity: "blocking"},
	}
	merged := MergeLinters(
		org,
		repo,
		func(l testLinter) (testLinter, bool) { return l, l.Name != "" },
		func(l testLinter) string { return l.Name },
		func(l testLinter) bool { return l.Severity == "advisory" },
		func(l testLinter) bool { return l.Severity == "blocking" },
		func(l testLinter) testLinter { l.Severity = "blocking"; return l },
	)
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged linters, got %+v", merged)
	}
	if merged[0].Severity != "blocking" || merged[0].Command != "gosec ./..." {
		t.Fatalf("blocking org linter was downgraded/weakened: %+v", merged[0])
	}
	if merged[1].Severity != "blocking" || merged[1].Command != "golangci-lint run" {
		t.Fatalf("advisory org linter was not upgraded cleanly: %+v", merged[1])
	}
	if merged[2].Name != "extra" {
		t.Fatalf("expected repo linter appended: %+v", merged[2])
	}
}

func TestResolveSafeSubpathAndReadTruncatedUTF8(t *testing.T) {
	root := t.TempDir()
	canonRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "escape.txt")
	writeTestFile(t, outside, "secret")
	if err := os.Symlink(outside, filepath.Join(root, "escape.txt")); err != nil {
		t.Skipf("symlink not supported (#289): %v", err)
	}
	if _, err := ResolveSafeSubpath(canonRoot, "escape.txt"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape, got %v", err)
	}

	bigPath := filepath.Join(root, "rubric.md")
	writeTestFile(t, bigPath, strings.Repeat("a", 128))
	truncated, err := ReadTruncatedUTF8(bigPath, 64, "\n[truncated]")
	if err != nil {
		t.Fatalf("ReadTruncatedUTF8 error: %v", err)
	}
	if len(truncated) > 64 || !strings.HasSuffix(truncated, "\n[truncated]") {
		t.Fatalf("unexpected truncated output (len=%d): %q", len(truncated), truncated)
	}
}

func TestAddonSkillAndInstruction(t *testing.T) {
	skill := InitSkill()
	if !strings.Contains(skill, "name: standards-init") || !strings.Contains(skill, "AGENTS.md") {
		t.Fatalf("unexpected embedded InitSkill:\n%s", skill)
	}
	inst := BuildInitInstruction("/tmp/demo-repo", "publishing", true)
	for _, want := range []string{
		"# Standards Init (publishing)",
		"**Target Repository:** `demo-repo`",
		"**Mode:** `publishing`",
		"**Force Overwrite:** `true`",
		"name: standards-init",
	} {
		if !strings.Contains(inst, want) {
			t.Fatalf("BuildInitInstruction missing %q:\n%s", want, inst)
		}
	}
	if strings.Contains(inst, "/tmp/demo-repo") {
		t.Fatalf("BuildInitInstruction should not leak full path:\n%s", inst)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
