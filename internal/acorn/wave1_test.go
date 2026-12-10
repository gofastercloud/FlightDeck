package acorn

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWave1BuiltinCatalogue(t *testing.T) {
	opts := LoadOptions{XDGConfigHome: t.TempDir()}
	summaries, err := List(opts)
	if err != nil {
		t.Fatalf("List(wave1) error = %v", err)
	}

	gotNames := make([]string, 0, len(summaries))
	for _, s := range summaries {
		gotNames = append(gotNames, s.Name)
	}

	wantNames := []string{"devops", "hostmaster", "press", "software-architect", "studio", "threat-model", "web-agency"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("List(wave1) names = %v, want %v", gotNames, wantNames)
	}

	for _, parked := range []string{"proof", "scout"} {
		if slices.Contains(gotNames, parked) {
			t.Fatalf("List(wave1) unexpectedly contains Wave 2 cartridge %q", parked)
		}
	}
}

func TestWave1CartridgesLoadAndSyncSkills(t *testing.T) {
	wave1 := []string{"devops", "threat-model", "press", "studio", "hostmaster", "software-architect", "web-agency"}
	for _, name := range wave1 {
		t.Run(name, func(t *testing.T) {
			opts := LoadOptions{XDGConfigHome: t.TempDir()}
			a, err := Load(name, opts)
			if err != nil {
				t.Fatalf("Load(%q) error = %v", name, err)
			}
			if a.Source != SourceBuiltin {
				t.Errorf("Source = %q, want %q", a.Source, SourceBuiltin)
			}
			wantMode := ArtifactModeDocument
			if name == "web-agency" || name == "devops" {
				wantMode = ArtifactModeCode
			}
			if a.Manifest.ArtifactMode != wantMode {
				t.Errorf("ArtifactMode = %q, want %q", a.Manifest.ArtifactMode, wantMode)
			}
			if a.Manifest.Verify.EffectiveRevertCheck(wantMode) {
				t.Errorf("EffectiveRevertCheck(%s) = true, want false", wantMode)
			}
			for _, role := range ValidPersonaRoles {
				if strings.TrimSpace(a.Personas[role]) == "" {
					t.Errorf("Personas[%q] is empty", role)
				}
			}
			if strings.TrimSpace(a.CriticRubric) == "" {
				t.Errorf("CriticRubric is empty")
			}
			if len(a.Skills) == 0 {
				t.Fatalf("len(Skills) = 0, want > 0")
			}

			workdir := t.TempDir()
			cacheRoot := t.TempDir()

			firstSynced, err := SyncSkills(a, workdir, cacheRoot)
			if err != nil {
				t.Fatalf("SyncSkills(first) error = %v", err)
			}
			secondSynced, err := SyncSkills(a, workdir, cacheRoot)
			if err != nil {
				t.Fatalf("SyncSkills(second) error = %v", err)
			}
			if !slices.Equal(firstSynced, secondSynced) {
				t.Errorf("SyncSkills not idempotent: %v vs %v", firstSynced, secondSynced)
			}

			for _, sk := range a.Skills {
				for _, root := range []string{".agents", ".claude"} {
					linkPath := filepath.Join(workdir, root, "skills", sk.Name)
					info, err := os.Lstat(linkPath)
					if err != nil {
						t.Fatalf("Lstat(%s) error = %v", linkPath, err)
					}
					if info.Mode()&os.ModeSymlink == 0 {
						t.Errorf("%s is not a symlink", linkPath)
					}
					skillMD := filepath.Join(linkPath, "SKILL.md")
					if _, err := os.Stat(skillMD); err != nil {
						t.Errorf("Stat(%s) error = %v", skillMD, err)
					}
				}
			}
		})
	}
}

func TestResolveUserTierBaseRelativeXDGConfigHome(t *testing.T) {
	parent := t.TempDir()
	relXDG := "rel-xdg"
	acornDir := filepath.Join(parent, relXDG, "bsq", "acorns", "custom-acorn")
	if err := os.MkdirAll(acornDir, 0o755); err != nil {
		t.Fatalf("mkdir custom-acorn: %v", err)
	}
	if err := os.WriteFile(filepath.Join(acornDir, "acorn.json"), []byte(`{"name":"custom-acorn","version":"0.1.0"}`), 0o644); err != nil {
		t.Fatalf("write acorn.json: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(parent); err != nil {
		t.Fatalf("Chdir(%s): %v", parent, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	a, err := Load("custom-acorn", LoadOptions{XDGConfigHome: relXDG})
	if err != nil {
		t.Fatalf("Load with relative XDGConfigHome error = %v", err)
	}
	if a.Source != SourceUser {
		t.Errorf("Source = %q, want %q", a.Source, SourceUser)
	}
}

func TestCheckThreatModelIntermediateDirSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	workdir := t.TempDir()
	secDir := filepath.Join(workdir, "security")
	if err := os.MkdirAll(secDir, 0o755); err != nil {
		t.Fatalf("mkdir security: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(workdir, "linked-dir")); err != nil {
		t.Fatalf("symlink linked-dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "threat-model.md"), []byte("See `linked-dir/secret.go:1`.\n"), 0o644); err != nil {
		t.Fatalf("write threat-model.md: %v", err)
	}

	diags, err := CheckThreatModel(workdir)
	if err != nil {
		t.Fatalf("CheckThreatModel error = %v", err)
	}
	if len(diags) == 0 || !strings.Contains(diags[0], "escapes repository root via symlink") {
		t.Fatalf("expected symlink escape diagnostic, got %v", diags)
	}
}
