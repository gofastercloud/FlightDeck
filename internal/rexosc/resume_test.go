package rexosc

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const specTestToken = "dummy-token-replace-me"

func TestFormatResume_OfficialSpecVectors(t *testing.T) {
	ts := time.Unix(1795543200, 0)

	t.Run("clear", func(t *testing.T) {
		got, err := FormatResumeClear(74877, ts, specTestToken)
		if err != nil {
			t.Fatalf("FormatResumeClear error: %v", err)
		}
		want := "\033]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\033\\"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("lazygit_with_cwd", func(t *testing.T) {
		got, err := FormatResume(ResumeRecord{
			PID:  74877,
			Time: ts,
			Argv: []string{"lazygit"},
			Cwd:  "/home/user/src/project",
		}, specTestToken)
		if err != nil {
			t.Fatalf("FormatResume error: %v", err)
		}
		want := "\033]7577;pid=74877:time=1795543200:argv=bGF6eWdpdA==:cwd=L2hvbWUvdXNlci9zcmMvcHJvamVjdA==:mac=35cb909805c380336efd3689a125acc774a9dec8422a1d21492ebec06ca758e1\033\\"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("nvim_without_cwd", func(t *testing.T) {
		got, err := FormatResume(ResumeRecord{
			PID:  74877,
			Time: ts,
			Argv: []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"},
		}, specTestToken)
		if err != nil {
			t.Fatalf("FormatResume error: %v", err)
		}
		want := "\033]7577;pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b\033\\"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestFormatResume_EmptyTokenNoOp(t *testing.T) {
	got, err := FormatResume(ResumeRecord{
		PID:  123,
		Time: time.Unix(1795543200, 0),
		Argv: []string{"flightdeck", "dash"},
		Cwd:  "/tmp",
	}, "")
	if err != nil || got != "" {
		t.Fatalf("expected (\"\", nil), got (%q, %v)", got, err)
	}

	gotClear, err := FormatResumeClear(123, time.Unix(1795543200, 0), "")
	if err != nil || gotClear != "" {
		t.Fatalf("expected (\"\", nil), got (%q, %v)", gotClear, err)
	}
}

func TestFormatResume_ValidationErrors(t *testing.T) {
	validTime := time.Unix(1795543200, 0)

	cases := []struct {
		name string
		rec  ResumeRecord
	}{
		{"zero_pid", ResumeRecord{PID: 0, Time: validTime, Argv: []string{"flightdeck"}}},
		{"negative_pid", ResumeRecord{PID: -1, Time: validTime, Argv: []string{"flightdeck"}}},
		{"zero_time", ResumeRecord{PID: 1, Time: time.Time{}, Argv: []string{"flightdeck"}}},
		{"negative_time", ResumeRecord{PID: 1, Time: time.Unix(-5, 0), Argv: []string{"flightdeck"}}},
		{"empty_argv", ResumeRecord{PID: 1, Time: validTime, Argv: nil}},
		{"empty_arg0", ResumeRecord{PID: 1, Time: validTime, Argv: []string{""}}},
		{"relative_dot_slash", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"./flightdeck"}}},
		{"relative_subdir", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"bin/flightdeck"}}},
		{"backslash_arg0", ResumeRecord{PID: 1, Time: validTime, Argv: []string{`bin\flightdeck`}}},
		{"leading_dash_arg0", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"-flightdeck"}}},
		{"relative_cwd", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck"}, Cwd: "relative/dir"}},
		{"c0_control_in_argv", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck", "bad\narg"}}},
		{"del_control_in_argv", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck", "bad\x7farg"}}},
		{"c1_control_in_argv", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck", "bad\u0085arg"}}},
		{"c0_control_in_cwd", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck"}, Cwd: "/tmp/bad\x00dir"}},
		{"invalid_utf8_argv", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck", string([]byte{0xff})}}},
		{"invalid_utf8_cwd", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck"}, Cwd: "/tmp/" + string([]byte{0xff})}},
		{"too_many_args", ResumeRecord{PID: 1, Time: validTime, Argv: makeTooManyArgs(65)}},
		{"exceeds_2048_bytes", ResumeRecord{PID: 1, Time: validTime, Argv: []string{"flightdeck", strings.Repeat("a", 1600)}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := FormatResume(tc.rec, specTestToken); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestFormatResumeClear_ValidationErrors(t *testing.T) {
	if _, err := FormatResumeClear(0, time.Unix(1795543200, 0), specTestToken); err == nil {
		t.Fatal("expected error for pid=0")
	}
	if _, err := FormatResumeClear(1, time.Time{}, specTestToken); err == nil {
		t.Fatal("expected error for zero time")
	}
}

func TestConsumeResumeToken(t *testing.T) {
	t.Setenv(tokenEnvVar, "secret-token-value")
	got := ConsumeResumeToken()
	if got != "secret-token-value" {
		t.Fatalf("got %q, want %q", got, "secret-token-value")
	}
	if val, ok := os.LookupEnv(tokenEnvVar); ok {
		t.Fatalf("expected %s to be unset, still set to %q", tokenEnvVar, val)
	}
	if empty := ConsumeResumeToken(); empty != "" {
		t.Fatalf("expected empty token on second call, got %q", empty)
	}
}

func TestResolveExecutable(t *testing.T) {
	exe := ResolveExecutable()
	if exe == "" {
		t.Fatal("ResolveExecutable returned empty string")
	}
	if exe != "flightdeck" && !filepath.IsAbs(exe) {
		t.Fatalf("expected absolute path or fallback 'flightdeck', got %q", exe)
	}
}

func TestEmitResumeAndClear(t *testing.T) {
	var buf bytes.Buffer
	if err := EmitResume(&buf, specTestToken, []string{"/usr/local/bin/flightdeck", "dash"}, "/tmp"); err != nil {
		t.Fatalf("EmitResume error: %v", err)
	}
	if !strings.HasPrefix(buf.String(), osc7577Prefix) || !strings.HasSuffix(buf.String(), osc7577Suffix) {
		t.Fatalf("unexpected EmitResume output: %q", buf.String())
	}

	buf.Reset()
	if err := EmitResumeClear(&buf, specTestToken); err != nil {
		t.Fatalf("EmitResumeClear error: %v", err)
	}
	if !strings.Contains(buf.String(), ":clear=1:mac=") {
		t.Fatalf("unexpected EmitResumeClear output: %q", buf.String())
	}

	buf.Reset()
	if err := EmitResume(&buf, "", []string{"bsq"}, "/tmp"); err != nil {
		t.Fatalf("EmitResume empty token error: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected no output for empty token, got %q", buf.String())
	}
}

func TestBorderSquirrelResumeTrustLua(t *testing.T) {
	for _, needle := range []string{
		`rex.set("resume.trust.bordersquirrel"`,
		`command = { "bsq", { "dash", "fleet", "issues", "prs", "tests" } }`,
		`["--once"] = "refuse"`,
		`["--session"]`,
		`["--project"]`,
		`["--yolo"]`,
	} {
		if !strings.Contains(BorderSquirrelResumeTrustLua, needle) {
			t.Errorf("BorderSquirrelResumeTrustLua missing %s", needle)
		}
	}
	if !strings.Contains(FlightDeckResumeTrustLua, `rex.set("resume.trust.flightdeck"`) {
		t.Error("FlightDeckResumeTrustLua compat constant missing resume.trust.flightdeck")
	}
}

func makeTooManyArgs(n int) []string {
	out := make([]string, n)
	out[0] = "flightdeck"
	for i := 1; i < n; i++ {
		out[i] = "x"
	}
	return out
}
