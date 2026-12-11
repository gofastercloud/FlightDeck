package cli

import (
	"bytes"
	"encoding/xml"
	"path/filepath"
	"strings"
	"testing"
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
