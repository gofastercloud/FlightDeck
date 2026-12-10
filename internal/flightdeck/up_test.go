package flightdeck

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type onboardFakeUpRunner struct {
	sessions []RexSessionInfo
	calls    []string
}

func (f *onboardFakeUpRunner) ListSessions() ([]RexSessionInfo, error) {
	return f.sessions, nil
}

func (f *onboardFakeUpRunner) SessionView(session string) (rexViewResponse, error) {
	return rexViewResponse{}, nil
}

func (f *onboardFakeUpRunner) APICall(session, method string, payload []byte) ([]byte, error) {
	f.calls = append(f.calls, method)
	return json.Marshal(map[string]string{"session_id": "sess-1"})
}

func (f *onboardFakeUpRunner) KillSession(session string) error {
	return nil
}

func lookPathFor(available ...string) func(string) (string, error) {
	set := make(map[string]bool, len(available))
	for _, name := range available {
		set[name] = true
	}
	return func(name string) (string, error) {
		if set[name] {
			return "/usr/local/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
}

func TestResolveUpBackend(t *testing.T) {
	t.Run("explicit overrides detection", func(t *testing.T) {
		got, err := ResolveUpBackend(BackendDetectOptions{
			Explicit: "claude",
			LookPath: lookPathFor("agy"),
		})
		if err != nil {
			t.Fatalf("ResolveUpBackend: %v", err)
		}
		if got != BackendClaude {
			t.Fatalf("got %q, want %q", got, BackendClaude)
		}
	})

	t.Run("env overrides detection", func(t *testing.T) {
		got, err := ResolveUpBackend(BackendDetectOptions{
			Getenv:   func(k string) string { if k == "FLIGHTDECK_BACKEND" { return "claude" }; return "" },
			LookPath: lookPathFor("agy"),
		})
		if err != nil {
			t.Fatalf("ResolveUpBackend: %v", err)
		}
		if got != BackendClaude {
			t.Fatalf("got %q, want %q", got, BackendClaude)
		}
	})

	t.Run("only agy installed", func(t *testing.T) {
		got, err := ResolveUpBackend(BackendDetectOptions{
			Getenv:   func(string) string { return "" },
			LookPath: lookPathFor("agy"),
		})
		if err != nil {
			t.Fatalf("ResolveUpBackend: %v", err)
		}
		if got != BackendAgy {
			t.Fatalf("got %q, want %q", got, BackendAgy)
		}
	})

	t.Run("only claude installed", func(t *testing.T) {
		got, err := ResolveUpBackend(BackendDetectOptions{
			Getenv:   func(string) string { return "" },
			LookPath: lookPathFor("claude"),
		})
		if err != nil {
			t.Fatalf("ResolveUpBackend: %v", err)
		}
		if got != BackendClaude {
			t.Fatalf("got %q, want %q", got, BackendClaude)
		}
	})

	t.Run("both installed non-TTY defaults to agy", func(t *testing.T) {
		var stderr bytes.Buffer
		got, err := ResolveUpBackend(BackendDetectOptions{
			Getenv:   func(string) string { return "" },
			LookPath: lookPathFor("agy", "claude"),
			IsTTY:    func() bool { return false },
			Stderr:   &stderr,
		})
		if err != nil {
			t.Fatalf("ResolveUpBackend: %v", err)
		}
		if got != BackendAgy {
			t.Fatalf("got %q, want %q", got, BackendAgy)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected no prompt in non-TTY mode, got %q", stderr.String())
		}
	})

	t.Run("both installed TTY choices", func(t *testing.T) {
		cases := []struct {
			input string
			want  Backend
		}{
			{input: "\n", want: BackendAgy},
			{input: "1\n", want: BackendAgy},
			{input: "agy\n", want: BackendAgy},
			{input: "2\n", want: BackendClaude},
			{input: "claude\n", want: BackendClaude},
		}
		for _, tc := range cases {
			var stderr bytes.Buffer
			got, err := ResolveUpBackend(BackendDetectOptions{
				Getenv:   func(string) string { return "" },
				LookPath: lookPathFor("agy", "claude"),
				IsTTY:    func() bool { return true },
				Stdin:    strings.NewReader(tc.input),
				Stderr:   &stderr,
			})
			if err != nil {
				t.Fatalf("input %q: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("input %q: got %q, want %q", tc.input, got, tc.want)
			}
			if !strings.Contains(stderr.String(), "Choose backend: [1] agy (default)  [2] claude") {
				t.Fatalf("input %q: missing prompt in stderr %q", tc.input, stderr.String())
			}
		}
	})

	t.Run("neither installed returns friendly error", func(t *testing.T) {
		_, err := ResolveUpBackend(BackendDetectOptions{
			Getenv:   func(string) string { return "" },
			LookPath: lookPathFor(),
		})
		if err == nil {
			t.Fatal("expected error when neither CLI is installed")
		}
		msg := err.Error()
		if !strings.Contains(msg, "agy") || !strings.Contains(msg, "claude") {
			t.Fatalf("expected install message mentioning agy and claude, got %q", msg)
		}
	})
}

func TestRunUpAutoInstallAndInitLuaTip(t *testing.T) {
	setupCompleteAgy := func(t *testing.T, home, xdg string) {
		t.Helper()
		geminiDir := filepath.Join(home, ".gemini", "config")
		if err := os.MkdirAll(filepath.Join(geminiDir, "rules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(geminiDir, "rules", "flightdeck-cos.md"), []byte("cos"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(geminiDir, "rules", "flightdeck-pm.md"), []byte("pm"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(geminiDir, "hooks.json"), []byte(`{"rex-osc7501":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallRexLuaModule(home, xdg); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("triggers auto-install when hooks or lua missing", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(t.TempDir(), "xdg")
		workdir := t.TempDir()
		stateDir := t.TempDir()

		var installedBackend Backend
		installCalls := 0
		var stdout bytes.Buffer

		err := RunUp(UpOptions{
			Session:  "FD-test",
			Workdir:  workdir,
			HomeDir:  home,
			StateDir: stateDir,
			SelfBin:  "/usr/local/bin/flightdeck",
			Runner:   &onboardFakeUpRunner{},
			LookPath: lookPathFor("agy"),
			Getenv: func(k string) string {
				if k == "XDG_CONFIG_HOME" {
					return xdg
				}
				return ""
			},
			Stdout: &stdout,
			InstallBackend: func(selfBin string, backend Backend) error {
				installCalls++
				installedBackend = backend
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		if installCalls != 1 || installedBackend != BackendAgy {
			t.Fatalf("installCalls=%d backend=%q, want 1, %q", installCalls, installedBackend, BackendAgy)
		}
		if !strings.Contains(stdout.String(), RexInitLuaTip) {
			t.Fatalf("expected init.lua tip in stdout, got %q", stdout.String())
		}
	})

	t.Run("skips auto-install when already installed and suppresses tip when init.lua has flightdeck", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(t.TempDir(), "xdg")
		workdir := t.TempDir()
		stateDir := t.TempDir()

		setupCompleteAgy(t, home, xdg)
		initPath := filepath.Join(RexConfigDir(home, xdg), "init.lua")
		if err := os.WriteFile(initPath, []byte(`require("flightdeck")`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		installCalls := 0
		var stdout bytes.Buffer
		err := RunUp(UpOptions{
			Session:  "FD-test",
			Workdir:  workdir,
			HomeDir:  home,
			StateDir: stateDir,
			SelfBin:  "/usr/local/bin/flightdeck",
			Runner:   &onboardFakeUpRunner{},
			LookPath: lookPathFor("agy"),
			Getenv: func(k string) string {
				if k == "XDG_CONFIG_HOME" {
					return xdg
				}
				return ""
			},
			Stdout: &stdout,
			InstallBackend: func(selfBin string, backend Backend) error {
				installCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		if installCalls != 0 {
			t.Fatalf("expected 0 install calls when already installed, got %d", installCalls)
		}
		if strings.Contains(stdout.String(), RexInitLuaTip) {
			t.Fatalf("expected init.lua tip to be suppressed, got %q", stdout.String())
		}
	})

	t.Run("shows tip when init.lua exists without flightdeck", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(t.TempDir(), "xdg")
		workdir := t.TempDir()
		stateDir := t.TempDir()

		setupCompleteAgy(t, home, xdg)
		initPath := filepath.Join(RexConfigDir(home, xdg), "init.lua")
		if err := os.WriteFile(initPath, []byte("-- custom init\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var stdout bytes.Buffer
		err := RunUp(UpOptions{
			Session:  "FD-test",
			Workdir:  workdir,
			HomeDir:  home,
			StateDir: stateDir,
			SelfBin:  "/usr/local/bin/flightdeck",
			Runner:   &onboardFakeUpRunner{},
			LookPath: lookPathFor("agy"),
			Getenv: func(k string) string {
				if k == "XDG_CONFIG_HOME" {
					return xdg
				}
				return ""
			},
			Stdout: &stdout,
			InstallBackend: func(selfBin string, backend Backend) error {
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		if !strings.Contains(stdout.String(), RexInitLuaTip) {
			t.Fatalf("expected init.lua tip when flightdeck is absent from init.lua, got %q", stdout.String())
		}
	})
}
