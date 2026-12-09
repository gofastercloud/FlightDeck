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
	if _, err := InstallRexLuaModule(home, ""); err != nil {
		t.Fatal(err)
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

	if len(results) != 8 {
		t.Fatalf("expected 8 check results, got %d", len(results))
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
	if !strings.Contains(rendered, "8 passed, 0 warnings, 0 failed") {
		t.Errorf("unexpected rendered summary:\n%s", rendered)
	}
}

func TestRunDoctorOptionalWarnings(t *testing.T) {
	home := setupValidDoctorHome(t, false)
	// Remove rex skill and rex lua module to trigger WARN.
	if err := os.RemoveAll(filepath.Join(home, ".gemini", "config", "skills", "rex")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, ".config", "rex", "flightdeck.lua")); err != nil {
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
	if results[5].Status != CheckWarn || results[6].Status != CheckWarn || results[7].Status != CheckWarn {
		t.Fatalf("expected rex skill, rex lua module, and blinkt to WARN, got %+v, %+v, and %+v", results[5], results[6], results[7])
	}

	rendered := RenderDoctor(results)
	if !strings.Contains(rendered, "5 passed, 3 warnings, 0 failed") {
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

func setupValidClaudeDoctorHome(t *testing.T, symlinkSkill bool) string {
	t.Helper()
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}

	settings := `{
  "env": {
    "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS": "1"
  },
  "hooks": {
    "UserPromptSubmit": [{"matcher": "", "hooks": [{"type": "command", "command": "flightdeck hook working"}]}],
    "Stop": [{"matcher": "", "hooks": [{"type": "command", "command": "flightdeck hook stop"}]}]
  }
}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "flightdeck-cos.md"), []byte("# Claude CoS rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	skillDst := filepath.Join(claudeDir, "skills", "rex")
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
	if _, err := InstallRexLuaModule(home, ""); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRunDoctorClaudeAllPass(t *testing.T) {
	home := setupValidClaudeDoctorHome(t, true)
	results := RunDoctor(DoctorOptions{
		Home:       home,
		Backend:    BackendClaude,
		BlinktAddr: "127.0.0.1:8789",
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			if name == "claude" && len(args) > 0 && args[0] == "--help" {
				return []byte("Usage: claude [options]\n  --teammate-mode <mode>\n"), nil
			}
			return []byte("Logged in to github.com"), nil
		},
		ProbeHTTP: func(addr string) bool {
			return true
		},
	})

	if len(results) != 9 {
		t.Fatalf("expected 9 check results, got %d", len(results))
	}
	if code := DoctorExitCode(results); code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	for _, r := range results {
		if r.Status != CheckPass {
			t.Errorf("check %s expected PASS, got %s (%s)", r.Name, r.Status, r.Detail)
		}
	}

	if !strings.Contains(results[6].Detail, "->") {
		t.Errorf("expected symlink target in rex skill detail, got %q", results[6].Detail)
	}

	rendered := RenderDoctor(results)
	if !strings.Contains(rendered, "9 passed, 0 warnings, 0 failed") {
		t.Errorf("unexpected rendered summary:\n%s", rendered)
	}
}

func TestCheckRexLuaModule(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "xdg")

	// Missing module must WARN (never FAIL).
	res := checkRexLuaModule(home, xdg)
	if res.Status != CheckWarn {
		t.Fatalf("expected CheckWarn when missing, got %+v", res)
	}

	// Empty module must WARN.
	dst, err := InstallRexLuaModule(home, xdg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := checkRexLuaModule(home, xdg); res.Status != CheckWarn {
		t.Fatalf("expected CheckWarn when empty, got %+v", res)
	}

	// Valid module must PASS.
	if _, err := InstallRexLuaModule(home, xdg); err != nil {
		t.Fatal(err)
	}
	res = checkRexLuaModule(home, xdg)
	if res.Status != CheckPass || res.Detail != dst {
		t.Fatalf("expected CheckPass with %q, got %+v", dst, res)
	}
}

func TestRunDoctorClaudeAgentTeamsUnavailableFails(t *testing.T) {
	home := setupValidClaudeDoctorHome(t, false)

	// Case 1: claude present, but --help lacks --teammate-mode.
	results := RunDoctor(DoctorOptions{
		Home:    home,
		Backend: BackendClaude,
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			if name == "claude" {
				return []byte("Usage: claude [options]\n  --model <model>\n"), nil
			}
			return []byte("Logged in"), nil
		},
		ProbeHTTP: func(addr string) bool { return false },
	})

	if code := DoctorExitCode(results); code != 1 {
		t.Fatalf("expected exit code 1 when --teammate-mode missing, got %d", code)
	}
	byName := map[string]CheckResult{}
	for _, r := range results {
		byName[r.Name] = r
	}
	if byName["claude"].Status != CheckPass {
		t.Errorf("expected claude PASS, got %+v", byName["claude"])
	}
	if byName["claude teams"].Status != CheckFail || !strings.Contains(byName["claude teams"].Detail, "--teammate-mode") {
		t.Errorf("expected claude teams FAIL mentioning --teammate-mode, got %+v", byName["claude teams"])
	}

	// Case 2: claude binary missing from PATH -> both claude and claude teams FAIL.
	resultsMissing := RunDoctor(DoctorOptions{
		Home:    home,
		Backend: BackendClaude,
		LookPath: func(name string) (string, error) {
			if name == "claude" {
				return "", errors.New("not found")
			}
			return "/usr/local/bin/" + name, nil
		},
		RunCmd:    func(name string, args ...string) ([]byte, error) { return []byte("ok"), nil },
		ProbeHTTP: func(addr string) bool { return false },
	})
	if code := DoctorExitCode(resultsMissing); code != 1 {
		t.Fatalf("expected exit code 1 when claude missing, got %d", code)
	}
	byNameMissing := map[string]CheckResult{}
	for _, r := range resultsMissing {
		byNameMissing[r.Name] = r
	}
	if byNameMissing["claude"].Status != CheckFail {
		t.Errorf("expected claude FAIL, got %+v", byNameMissing["claude"])
	}
	if byNameMissing["claude teams"].Status != CheckFail {
		t.Errorf("expected claude teams FAIL, got %+v", byNameMissing["claude teams"])
	}
}

func TestRunDoctorClaudeSettingsMissingEnvOrHooks(t *testing.T) {
	home := setupValidClaudeDoctorHome(t, false)
	// Missing CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS and Stop hook.
	badSettings := `{
  "env": {},
  "hooks": {
    "UserPromptSubmit": [{"matcher": "", "hooks": [{"type": "command", "command": "flightdeck hook working"}]}]
  }
}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(badSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	results := RunDoctor(DoctorOptions{
		Home:    home,
		Backend: BackendClaude,
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(name string, args ...string) ([]byte, error) {
			if name == "claude" {
				return []byte("--teammate-mode"), nil
			}
			return []byte("ok"), nil
		},
		ProbeHTTP: func(addr string) bool { return false },
	})

	if code := DoctorExitCode(results); code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	var settingsRes CheckResult
	for _, r := range results {
		if r.Name == "settings.json" {
			settingsRes = r
			break
		}
	}
	if settingsRes.Status != CheckFail {
		t.Fatalf("expected settings.json FAIL, got %+v", settingsRes)
	}
	if !strings.Contains(settingsRes.Detail, "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS") || !strings.Contains(settingsRes.Detail, "hooks.Stop") {
		t.Errorf("expected settings.json detail to mention missing env and Stop hook, got %q", settingsRes.Detail)
	}
}
