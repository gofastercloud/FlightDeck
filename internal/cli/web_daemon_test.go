package cli

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestWebDaemonInjectsHomeAndPath(t *testing.T) {
	t.Parallel()

	t.Run("darwin launchd", func(t *testing.T) {
		t.Parallel()
		home := filepath.Join(t.TempDir(), "user&co")
		var out bytes.Buffer
		opts := DaemonOptions{
			GOOS:    "darwin",
			Home:    home,
			BinPath: "/opt/custom/bin/bsq",
			Getenv: func(k string) string {
				if k == "PATH" {
					return "/custom/bin"
				}
				return ""
			},
			Stdout: &out,
		}
		if err := PrintDaemon(opts); err != nil {
			t.Fatalf("PrintDaemon darwin: %v", err)
		}
		got := out.String()
		for _, want := range []string{
			"<key>EnvironmentVariables</key>",
			"<key>HOME</key>",
			"<string>" + home + "</string>",
			"<key>PATH</key>",
			"/opt/homebrew/bin",
			"/opt/custom/bin",
			"/custom/bin",
		} {
			escaped := want
			if strings.Contains(want, "&") && !strings.HasPrefix(want, "<") {
				var b strings.Builder
				_ = xml.EscapeText(&b, []byte(want))
				escaped = b.String()
			} else if strings.HasPrefix(want, "<string>") && strings.Contains(want, "&") {
				var b strings.Builder
				_ = xml.EscapeText(&b, []byte(home))
				escaped = "<string>" + b.String() + "</string>"
			}
			if !strings.Contains(got, escaped) {
				t.Fatalf("launchd plist missing %q:\n%s", escaped, got)
			}
		}
	})

	t.Run("linux systemd", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		var out bytes.Buffer
		opts := DaemonOptions{
			GOOS:    "linux",
			Home:    home,
			BinPath: "/home/alice/.local/bin/bsq",
			Getenv: func(k string) string {
				if k == "PATH" {
					return "/usr/local/sbin"
				}
				return ""
			},
			Stdout: &out,
		}
		if err := PrintDaemon(opts); err != nil {
			t.Fatalf("PrintDaemon linux: %v", err)
		}
		got := out.String()
		for _, want := range []string{
			`Environment="HOME=` + home + `"`,
			`Environment="PATH=`,
			filepath.Join(home, ".local", "bin"),
			"/opt/homebrew/bin",
			"/usr/local/sbin",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("systemd unit missing %q:\n%s", want, got)
			}
		}
	})
}

func TestWebDaemonDarwin(t *testing.T) {
	home := t.TempDir()
	stateHome := filepath.Join(home, "state")
	runner := &fakeWebRunner{}
	opts := DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/usr/local/bin/bsq",
		UID:     "501",
		Getenv: func(k string) string {
			if k == "XDG_STATE_HOME" {
				return stateHome
			}
			return ""
		},
		Runner: runner,
	}

	var printOut, printErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--print"}, &printOut, &printErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("print code=%d err=%s", code, printErr.String())
	}
	plistText := printOut.String()
	for _, want := range []string{
		"<string>dev.bordersquirrel.web</string>",
		"<string>/usr/local/bin/bsq</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		filepath.Join(stateHome, "bsq", "web.log"),
	} {
		if !strings.Contains(plistText, want) {
			t.Fatalf("plist missing %q:\n%s", want, plistText)
		}
	}

	var instOut, instErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--install"}, &instOut, &instErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("install code=%d err=%s", code, instErr.String())
	}
	plistPath := LaunchdPlistPath(home)
	if _, err := os.Stat(plistPath); err != nil {
		t.Fatalf("expected plist at %s: %v", plistPath, err)
	}
	if len(runner.calls) != 3 ||
		runner.calls[0].name != "launchctl" ||
		strings.Join(runner.calls[0].args, " ") != "bootout gui/501/dev.flightdeck.web" ||
		strings.Join(runner.calls[1].args, " ") != "bootout gui/501/dev.bordersquirrel.web" ||
		runner.calls[2].args[0] != "bootstrap" {
		t.Fatalf("unexpected launchctl calls: %+v", runner.calls)
	}

	runner.calls = nil
	var uninstOut, uninstErr bytes.Buffer
	if code := runWebCmdWithDeps([]string{"daemon", "--uninstall"}, &uninstOut, &uninstErr, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
		t.Fatalf("uninstall code=%d err=%s", code, uninstErr.String())
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("expected plist removed, err=%v", err)
	}
	if len(runner.calls) != 2 ||
		strings.Join(runner.calls[0].args, " ") != "bootout gui/501/dev.bordersquirrel.web" ||
		strings.Join(runner.calls[1].args, " ") != "bootout gui/501/dev.flightdeck.web" {
		t.Fatalf("unexpected uninstall launchctl calls: %+v", runner.calls)
	}
}

func TestWebDaemonBiometricPersistence(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"off", "approvals", "destructive"} {
		t.Run("flag/"+mode, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			for _, goos := range []string{"darwin", "linux"} {
				var out, errBuf bytes.Buffer
				opts := DaemonOptions{
					GOOS:    goos,
					Home:    home,
					BinPath: "/usr/local/bin/bsq",
					Getenv:  func(string) string { return "" },
				}
				code := runWebDaemon([]string{"print", "--biometric", mode}, &out, &errBuf, webRuntimeDeps{DaemonOpts: &opts})
				if code != 0 {
					t.Fatalf("%s print --biometric %s failed (code=%d): %s", goos, mode, code, errBuf.String())
				}
				got := out.String()
				if goos == "darwin" {
					if !strings.Contains(got, "<string>--biometric</string>") ||
						!strings.Contains(got, "<string>"+mode+"</string>") ||
						!strings.Contains(got, "<key>BSQ_WEB_BIOMETRIC</key>") {
						t.Fatalf("darwin plist missing biometric %q:\n%s", mode, got)
					}
				} else {
					if !strings.Contains(got, "ExecStart=/usr/local/bin/bsq web serve --biometric "+mode) ||
						!strings.Contains(got, `Environment="BSQ_WEB_BIOMETRIC=`+mode+`"`) {
						t.Fatalf("linux unit missing biometric %q:\n%s", mode, got)
					}
				}
			}
		})
	}

	t.Run("env resolution", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		var out, errBuf bytes.Buffer
		opts := DaemonOptions{
			GOOS:    "linux",
			Home:    home,
			BinPath: "/usr/local/bin/bsq",
			Getenv: func(k string) string {
				if k == bsq.EnvWebBiometric {
					return "destructive"
				}
				return ""
			},
		}
		if code := runWebDaemon([]string{"--print"}, &out, &errBuf, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
			t.Fatalf("env print failed (code=%d): %s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "ExecStart=/usr/local/bin/bsq web serve --biometric destructive") ||
			!strings.Contains(out.String(), `Environment="BSQ_WEB_BIOMETRIC=destructive"`) {
			t.Fatalf("missing env biometric in unit:\n%s", out.String())
		}
	})

	t.Run("invalid biometric rejected", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		for _, tc := range []struct {
			name string
			args []string
			env  string
		}{
			{name: "flag", args: []string{"print", "--biometric", "bogus"}},
			{name: "env", args: []string{"--print"}, env: "bogus"},
		} {
			var out, errBuf bytes.Buffer
			opts := DaemonOptions{
				GOOS:    "darwin",
				Home:    home,
				BinPath: "/usr/local/bin/bsq",
				Getenv: func(k string) string {
					if k == bsq.EnvWebBiometric {
						return tc.env
					}
					return ""
				},
			}
			if code := runWebDaemon(tc.args, &out, &errBuf, webRuntimeDeps{DaemonOpts: &opts}); code == 0 {
				t.Fatalf("%s: expected non-zero exit code for invalid biometric", tc.name)
			}
		}
	})
}

func TestWebDaemonPositionalAndFlagSubcommands(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	runner := &fakeWebRunner{}
	opts := DaemonOptions{
		GOOS:    "darwin",
		Home:    home,
		BinPath: "/usr/local/bin/bsq",
		UID:     "501",
		Getenv:  func(string) string { return "" },
		Runner:  runner,
	}

	for _, args := range [][]string{
		{"print"},
		{"--print"},
		{"--biometric", "approvals", "print"},
		{"install", "--biometric", "approvals"},
		{"uninstall"},
	} {
		var out, errBuf bytes.Buffer
		if code := runWebDaemon(args, &out, &errBuf, webRuntimeDeps{DaemonOpts: &opts}); code != 0 {
			t.Fatalf("args %v failed (code=%d): %s", args, code, errBuf.String())
		}
	}

	for _, badArgs := range [][]string{
		{},
		{"--print", "--install"},
		{"print", "--install"},
		{"bogus"},
	} {
		var out, errBuf bytes.Buffer
		if code := runWebDaemon(badArgs, &out, &errBuf, webRuntimeDeps{DaemonOpts: &opts}); code != 2 {
			t.Fatalf("bad args %v returned %d, want 2", badArgs, code)
		}
	}
}
