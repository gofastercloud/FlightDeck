package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestLoadOrgPack_EmptyReturnsNil(t *testing.T) {
	t.Parallel()
	pack, err := LoadOrgPack("")
	if err != nil {
		t.Fatalf("LoadOrgPack(\"\") unexpected error: %v", err)
	}
	if pack != nil {
		t.Fatalf("expected nil pack for empty dir, got %+v", pack)
	}
}

func TestLoadOrgPack_MissingOrNotDirErrors(t *testing.T) {
	t.Parallel()
	if _, err := LoadOrgPack(filepath.Join(t.TempDir(), "does-not-exist")); err == nil {
		t.Fatal("expected error for missing org-pack dir")
	}
	filePath := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrgPack(filePath); err == nil {
		t.Fatal("expected error when org-pack path is a file")
	}
}

func TestLoadOrgPack_LoadsValidContentsAndHandlesMissingOptionalFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "policy.json"), []byte(`{
		"forbidden_globs": ["secrets/**", ".env*"],
		"required_checks": ["go vet ./..."]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte("Always check error paths."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "linters.json"), []byte(`[
		{"name": "govet", "command": "go vet ./...", "severity": "blocking"},
		{"name": "style", "command": "gofmt -l .", "severity": "advisory"}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(dir, "skills", "org-sec")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Org Sec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Skill dir without SKILL.md should be ignored.
	if err := os.MkdirAll(filepath.Join(dir, "skills", "incomplete"), 0o755); err != nil {
		t.Fatal(err)
	}

	pack, err := LoadOrgPack(dir)
	if err != nil {
		t.Fatalf("LoadOrgPack error: %v", err)
	}
	if pack == nil {
		t.Fatal("expected non-nil OrgPack")
	}
	if !reflect.DeepEqual(pack.Policy.ForbiddenGlobs, []string{"secrets/**", ".env*"}) {
		t.Fatalf("ForbiddenGlobs = %v", pack.Policy.ForbiddenGlobs)
	}
	if !reflect.DeepEqual(pack.Policy.RequiredChecks, []string{"go vet ./..."}) {
		t.Fatalf("RequiredChecks = %v", pack.Policy.RequiredChecks)
	}
	if pack.CriticRubric != "Always check error paths." {
		t.Fatalf("CriticRubric = %q", pack.CriticRubric)
	}
	if len(pack.Linters) != 2 || pack.Linters[0].Severity != "blocking" || pack.Linters[1].Severity != "advisory" {
		t.Fatalf("Linters = %+v", pack.Linters)
	}
	if !reflect.DeepEqual(pack.SkillDirs, []string{"org-sec"}) {
		t.Fatalf("SkillDirs = %v", pack.SkillDirs)
	}

	// Empty org-pack directory with no optional files should succeed cleanly.
	emptyPack, err := LoadOrgPack(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrgPack(empty) error: %v", err)
	}
	if emptyPack == nil || len(emptyPack.Policy.ForbiddenGlobs) != 0 || emptyPack.CriticRubric != "" {
		t.Fatalf("unexpected empty pack: %+v", emptyPack)
	}
}

func TestLoadOrgPack_RejectsSymlinkEscape(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(outsideFile, []byte(`{"forbidden_globs":["*"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideSkill := filepath.Join(outside, "evil-skill")
	if err := os.MkdirAll(outsideSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSkill, "SKILL.md"), []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("policy.json symlink escape", func(t *testing.T) {
		packDir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(packDir, "policy.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrgPack(packDir); err == nil || !strings.Contains(err.Error(), "escapes pack root") {
			t.Fatalf("expected symlink escape error, got %v", err)
		}
	})

	t.Run("skill dir symlink escape", func(t *testing.T) {
		packDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(packDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideSkill, filepath.Join(packDir, "skills", "evil")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrgPack(packDir); err == nil || !strings.Contains(err.Error(), "escapes pack root") {
			t.Fatalf("expected skill symlink escape error, got %v", err)
		}
	})

	t.Run("nested skill symlink escape", func(t *testing.T) {
		packDir := t.TempDir()
		nestedDir := filepath.Join(packDir, "skills", "good-name", "references")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(packDir, "skills", "good-name", "SKILL.md"), []byte("# Skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(nestedDir, "leak.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrgPack(packDir); err == nil || !strings.Contains(err.Error(), "escapes pack root") {
			t.Fatalf("expected nested skill symlink escape error, got %v", err)
		}
	})

	t.Run("clean nested skill subdirectories pass", func(t *testing.T) {
		packDir := t.TempDir()
		nestedDir := filepath.Join(packDir, "skills", "clean-skill", "references", "deep")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(packDir, "skills", "clean-skill", "SKILL.md"), []byte("# Clean\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nestedDir, "guide.md"), []byte("guide"), 0o644); err != nil {
			t.Fatal(err)
		}
		pack, err := LoadOrgPack(packDir)
		if err != nil {
			t.Fatalf("LoadOrgPack unexpected error: %v", err)
		}
		if !reflect.DeepEqual(pack.SkillDirs, []string{"clean-skill"}) {
			t.Fatalf("SkillDirs = %v, want [clean-skill]", pack.SkillDirs)
		}
	})
}

func TestLoadOrgPack_RubricCappedAt16KB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oversized := strings.Repeat("a", bsq.MaxCriticRubricBytes+2048)
	if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte(oversized), 0o644); err != nil {
		t.Fatal(err)
	}
	pack, err := LoadOrgPack(dir)
	if err != nil {
		t.Fatalf("LoadOrgPack error: %v", err)
	}
	if len(pack.CriticRubric) > bsq.MaxCriticRubricBytes {
		t.Fatalf("expected rubric <= %d bytes, got %d", bsq.MaxCriticRubricBytes, len(pack.CriticRubric))
	}
	if !strings.HasSuffix(pack.CriticRubric, rubricTruncatedSuffix) {
		t.Fatalf("expected truncation suffix, got tail %q", pack.CriticRubric[len(pack.CriticRubric)-40:])
	}
}

func TestMonotonicMergeHelpers(t *testing.T) {
	t.Parallel()
	globs := MergeForbiddenGlobs([]string{"secrets/**", "*.pem"}, []string{"*.pem", "vendor/**"})
	if !reflect.DeepEqual(globs, []string{"secrets/**", "*.pem", "vendor/**"}) {
		t.Fatalf("MergeForbiddenGlobs = %v", globs)
	}

	mergedRubric := MergeCriticRubric("Org rule 1", "Repo rule 2")
	if !strings.HasPrefix(mergedRubric, OrgRubricHeading+"\nOrg rule 1") {
		t.Fatalf("expected org heading first, got:\n%s", mergedRubric)
	}
	if !strings.Contains(mergedRubric, RepoRubricHeading+"\nRepo rule 2") {
		t.Fatalf("expected repo rubric after org rubric, got:\n%s", mergedRubric)
	}

	orgLinters := []OrgPackLinter{
		{Name: "sec", Command: "gosec ./...", Severity: "blocking"},
		{Name: "lint", Command: "golangci-lint run", Severity: "advisory"},
	}
	repoLinters := []OrgPackLinter{
		{Name: "sec", Command: "true", Severity: "advisory"},    // attempt to downgrade & weaken
		{Name: "lint", Command: "custom", Severity: "blocking"}, // upgrade advisory -> blocking
		{Name: "extra", Command: "go vet ./...", Severity: "blocking"},
	}
	mergedLinters := MergeOrgAndRepoLinters(orgLinters, repoLinters)
	if len(mergedLinters) != 3 {
		t.Fatalf("expected 3 merged linters, got %+v", mergedLinters)
	}
	if mergedLinters[0].Name != "sec" || mergedLinters[0].Severity != "blocking" || mergedLinters[0].Command != "gosec ./..." {
		t.Fatalf("org blocking linter must not be downgraded or weakened: %+v", mergedLinters[0])
	}
	if mergedLinters[1].Name != "lint" || mergedLinters[1].Severity != "blocking" || mergedLinters[1].Command != "golangci-lint run" {
		t.Fatalf("expected advisory->blocking upgrade preserving org command: %+v", mergedLinters[1])
	}
	if mergedLinters[2].Name != "extra" || mergedLinters[2].Severity != "blocking" {
		t.Fatalf("expected repo extra linter appended: %+v", mergedLinters[2])
	}
}

func TestSyncOrgPackSkills_IdempotentAndNeverClobbers(t *testing.T) {
	t.Parallel()
	// Empty packDir is a no-op.
	if synced, err := SyncOrgPackSkills("", t.TempDir()); err != nil || len(synced) != 0 {
		t.Fatalf("expected no-op for empty packDir, got (%v, %v)", synced, err)
	}

	packDir := t.TempDir()
	skillSrc := filepath.Join(packDir, "skills", "org-review")
	if err := os.MkdirAll(skillSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("# Org Review\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	workdir := t.TempDir()
	synced, err := SyncOrgPackSkills(packDir, workdir)
	if err != nil {
		t.Fatalf("SyncOrgPackSkills error: %v", err)
	}
	if !reflect.DeepEqual(synced, []string{"org-review"}) {
		t.Fatalf("synced = %v", synced)
	}

	for _, rel := range []string{".agents/skills/org-review", ".claude/skills/org-review"} {
		dst := filepath.Join(workdir, rel)
		info, lerr := os.Lstat(dst)
		if lerr != nil {
			t.Fatalf("Lstat(%s) error: %v", dst, lerr)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink", dst)
		}
	}

	// Idempotent second run.
	if _, err := SyncOrgPackSkills(packDir, workdir); err != nil {
		t.Fatalf("idempotent SyncOrgPackSkills error: %v", err)
	}

	// Non-symlink user directory must NEVER be clobbered.
	workdir2 := t.TempDir()
	userSkillDir := filepath.Join(workdir2, ".agents", "skills", "org-review")
	if err := os.MkdirAll(userSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(userSkillDir, "user-notes.md")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncOrgPackSkills(packDir, workdir2); err == nil {
		t.Fatal("expected error when non-symlink user skill directory exists")
	}
	if got, readErr := os.ReadFile(sentinel); readErr != nil || string(got) != "keep me" {
		t.Fatalf("user file was clobbered: %v %q", readErr, string(got))
	}
}
