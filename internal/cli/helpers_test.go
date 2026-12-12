package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"strings"
	"testing"
)

func TestNewFlagSetAndParseFlags(t *testing.T) {
	var stderr bytes.Buffer
	fs := newFlagSet("sample", &stderr)
	val := fs.String("name", "", "name")

	if code, ok := parseFlags(fs, []string{"--name", "alice"}); !ok || code != 0 || *val != "alice" {
		t.Fatalf("expected parse success, got code=%d ok=%v val=%q", code, ok, *val)
	}

	stderr.Reset()
	fsHelp := newFlagSet("sample", &stderr)
	fsHelp.String("name", "", "name")
	if code, ok := parseFlags(fsHelp, []string{"--help"}); ok || code != 0 {
		t.Fatalf("expected (0, false) on --help, got (%d, %v)", code, ok)
	}

	stderr.Reset()
	fsErr := newFlagSet("sample", &stderr)
	fsErr.String("name", "", "name")
	if code, ok := parseFlags(fsErr, []string{"--unknown"}); ok || code != 2 {
		t.Fatalf("expected (2, false) on unknown flag, got (%d, %v)", code, ok)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined") {
		t.Fatalf("expected flag error in stderr, got %q", stderr.String())
	}
}

func TestParseFlagsMixed(t *testing.T) {
	var stderr bytes.Buffer
	fs := newFlagSet("mixed", &stderr)
	flagA := fs.Bool("a", false, "flag a")
	flagB := fs.String("b", "", "flag b")

	pos, err := parseFlagsMixed(fs, []string{"pos1", "--a", "pos2", "--b", "val", "--", "--not-a-flag"})
	if err != nil {
		t.Fatalf("parseFlagsMixed unexpected error: %v", err)
	}
	if !*flagA || *flagB != "val" {
		t.Fatalf("unexpected flags: a=%v b=%q", *flagA, *flagB)
	}
	wantPos := []string{"pos1", "pos2", "--not-a-flag"}
	if len(pos) != len(wantPos) {
		t.Fatalf("pos=%v, want %v", pos, wantPos)
	}
	for i := range wantPos {
		if pos[i] != wantPos[i] {
			t.Fatalf("pos[%d]=%q, want %q", i, pos[i], wantPos[i])
		}
	}

	fsHelp := newFlagSet("mixed-help", &stderr)
	if _, err := parseFlagsMixed(fsHelp, []string{"pos1", "-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
}

func TestWriteJSONHelpers(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := writeJSON(&stdout, &stderr, "bsq test", map[string]any{"ok": true, "n": 3})
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("writeJSON failed: code=%d stderr=%q", code, stderr.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid json output: %v (%q)", err, stdout.String())
	}
	if decoded["ok"] != true {
		t.Fatalf("unexpected decoded payload: %+v", decoded)
	}
	if !strings.Contains(stdout.String(), "\n  ") {
		t.Fatalf("expected indented JSON, got %q", stdout.String())
	}

	stdout.Reset()
	code = writeJSON(&stdout, &stderr, "bsq test", func() {})
	if code != 1 || !strings.Contains(stderr.String(), "bsq test: encode json:") {
		t.Fatalf("expected encode error, got code=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = writeCompactJSON(&stdout, &stderr, "bsq lsp", map[string]int{"x": 1})
	if code != 0 || strings.TrimSpace(stdout.String()) != `{"x":1}` {
		t.Fatalf("writeCompactJSON unexpected: code=%d stdout=%q", code, stdout.String())
	}

	stdout.Reset()
	code = writeJSONError(&stdout, "bad input")
	if code != 1 || strings.TrimSpace(stdout.String()) != `{"error":"bad input"}` {
		t.Fatalf("writeJSONError unexpected: code=%d stdout=%q", code, stdout.String())
	}
}

func TestIsJSONArgsAndEmitDeprecation(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"--workdir", "."}, false},
		{[]string{"--json"}, true},
		{[]string{"-json"}, true},
		{[]string{"--jsonl"}, true},
		{[]string{"--format", "json"}, true},
		{[]string{"--format=json"}, true},
		{[]string{"-format", "JSON"}, true},
		{[]string{"--format", "yaml"}, false},
		{[]string{"--", "--json"}, false},
	}
	for _, tc := range cases {
		if got := isJSONArgs(tc.args); got != tc.want {
			t.Errorf("isJSONArgs(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}

	var stderr bytes.Buffer
	t.Setenv("BSQ_NO_DEPRECATION_WARNINGS", "")
	emitDeprecation(&stderr, "lint", "acorn check", []string{"--workdir", "."})
	want := "bsq: \"bsq lint\" is deprecated and will be removed in v2.0.0; use \"bsq acorn check\" instead\n"
	if stderr.String() != want {
		t.Fatalf("emitDeprecation got %q, want %q", stderr.String(), want)
	}

	for _, suppressedArgs := range [][]string{{"--json"}, {"--jsonl"}, {"--format", "json"}, {"--format=json"}} {
		stderr.Reset()
		emitDeprecation(&stderr, "lint", "acorn check", suppressedArgs)
		if stderr.Len() != 0 {
			t.Fatalf("expected suppression for %v, got %q", suppressedArgs, stderr.String())
		}
	}

	t.Setenv("BSQ_NO_DEPRECATION_WARNINGS", "1")
	stderr.Reset()
	emitDeprecation(&stderr, "lint", "acorn check", nil)
	if stderr.Len() != 0 {
		t.Fatalf("expected suppression when BSQ_NO_DEPRECATION_WARNINGS=1, got %q", stderr.String())
	}
}

func TestContinueOnErrorCommandsDoNotExit(t *testing.T) {
	cmds := [][]string{
		{"dash"},
		{"prs"},
		{"issues"},
		{"tests"},
		{"review"},
		{"clip"},
		{"reset"},
		{"promote"},
		{"ls"},
		{"install"},
		{"upgrade"},
		{"fleet", "retro"},
		{"fleet", "dash"},
		{"fleet", "post"},
	}
	for _, c := range cmds {
		helpArgv := append([]string{"bsq"}, append(c, "--help")...)
		if code := Main(helpArgv, "test"); code != 0 {
			t.Errorf("%v --help returned %d, want 0", c, code)
		}
		badArgv := append([]string{"bsq"}, append(c, "--no-such-flag-xyz")...)
		if code := Main(badArgv, "test"); code != 2 {
			t.Errorf("%v --no-such-flag-xyz returned %d, want 2", c, code)
		}
	}
}
