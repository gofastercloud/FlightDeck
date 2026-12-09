package flightdeck

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupValidDoctorHome(t *testing.T, symlinkSkill bool) string {
	t.Helper()
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(filepath.Join(cfgDir, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}

	hooks := `{
  "rex-osc7501": {
    "SessionStart": [{"type": "command", "command": "flightdeck hook session-start"}],
    "PreInvocation": [{"type": "command", "command": "flightdeck hook working"}],
    "Stop": [{"type": "command", "command": "flightdeck hook stop"}]
  }
}`
	if err := os.WriteFile(filepath.Join(cfgDir, "hooks.json"), []byte(hooks), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "rules", "flightdeck-cos.md"), []byte("# CoS rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	skillDst := filepath.Join(cfgDir, "skills", "rex")
	if symlinkSkill {
		skillSrc := filepath.Join(home, ".agents", "skills", "rex")
		if err := os.MkdirAll(skillSrc, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("# Rex skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(skillSrc, skillDst); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.MkdirAll(skillDst, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDst, "SKILL.md"), []byte("# Rex skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestRunDoctorAllPass(t *testing.T) {
	home := setupValidDoctorHome(t, true)
	results := RunDoctor(DoctorOptions{
		Home:       home,
		BlinktAddr: "127.0.0.1:8789",
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			return []byte("Logged in to github.com"), nil
		},
		ProbeHTTP: func(addr string) bool {
			return true
		},
	})

	if len(results) != 7 {
		t.Fatalf("expected 7 check results, got %d", len(results))
	}
	if code := DoctorExitCode(results); code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	for _, r := range results {
		if r.Status != CheckPass {
			t.Errorf("check %s expected PASS, got %s (%s)", r.Name, r.Status, r.Detail)
		}
	}

	// Symlink target should be noted in rex skill detail.
	if !strings.Contains(results[5].Detail, "->") {
		t.Errorf("expected symlink target in rex skill detail, got %q", results[5].Detail)
	}

	rendered := RenderDoctor(results)
	if !strings.Contains(rendered, "7 passed, 0 warnings, 0 failed") {
		t.Errorf("unexpected rendered summary:\n%s", rendered)
	}
}

func TestRunDoctorOptionalWarnings(t *testing.T) {
	home := setupValidDoctorHome(t, false)
	// Remove rex skill to trigger WARN.
	if err := os.RemoveAll(filepath.Join(home, ".gemini", "config", "skills", "rex")); err != nil {
		t.Fatal(err)
	}

	results := RunDoctor(DoctorOptions{
		Home: home,
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			return []byte("ok"), nil
		},
		ProbeHTTP: func(addr string) bool {
			return false
		},
	})

	if code := DoctorExitCode(results); code != 0 {
		t.Fatalf("expected exit code 0 on warnings only, got %d", code)
	}
	if results[5].Status != CheckWarn || results[6].Status != CheckWarn {
		t.Fatalf("expected rex skill and blinkt to WARN, got %+v and %+v", results[5], results[6])
	}

	rendered := RenderDoctor(results)
	if !strings.Contains(rendered, "5 passed, 2 warnings, 0 failed") {
		t.Errorf("unexpected rendered summary:\n%s", rendered)
	}
}

func TestRunDoctorFailures(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(filepath.Join(cfgDir, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	// hooks.json missing Stop event.
	if err := os.WriteFile(filepath.Join(cfgDir, "hooks.json"), []byte(`{"SessionStart":[{}],"PreInvocation":[{}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Empty rules file should FAIL.
	if err := os.WriteFile(filepath.Join(cfgDir, "rules", "flightdeck-cos.md"), []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}

	results := RunDoctor(DoctorOptions{
		Home: home,
		LookPath: func(name string) (string, error) {
			if name == "rex" {
				return "", errors.New("not found")
			}
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			return []byte("not logged into any GitHub hosts"), errors.New("exit 1")
		},
		ProbeHTTP: func(addr string) bool {
			return false
		},
	})

	if code := DoctorExitCode(results); code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}

	byName := map[string]CheckResult{}
	for _, r := range results {
		byName[r.Name] = r
	}
	if byName["rex"].Status != CheckFail {
		t.Errorf("expected rex FAIL, got %+v", byName["rex"])
	}
	if byName["gh auth"].Status != CheckFail {
		t.Errorf("expected gh auth FAIL, got %+v", byName["gh auth"])
	}
	if byName["hooks.json"].Status != CheckFail || !strings.Contains(byName["hooks.json"].Detail, "Stop") {
		t.Errorf("expected hooks.json FAIL listing Stop, got %+v", byName["hooks.json"])
	}
	if byName["flightdeck-cos.md"].Status != CheckFail {
		t.Errorf("expected flightdeck-cos.md FAIL, got %+v", byName["flightdeck-cos.md"])
	}
}
