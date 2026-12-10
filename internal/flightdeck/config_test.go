package flightdeck

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadFlightdeckEnvKey(t *testing.T) {
	if got := ReadFlightdeckEnvKey("", "FOO"); got != "" {
		t.Fatalf("empty workdir: got %q, want empty", got)
	}

	dir := t.TempDir()
	if got := ReadFlightdeckEnvKey(dir, "FOO"); got != "" {
		t.Fatalf("missing file: got %q, want empty", got)
	}

	content := `
# comment line
  # indented comment
PLAIN=alpha
export EXPORTED=beta
DOUBLE_QUOTED="gamma delta"
SINGLE_QUOTED='epsilon'
SPACED =  zeta  
`
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte(content), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}

	cases := []struct {
		key  string
		want string
	}{
		{"PLAIN", "alpha"},
		{"EXPORTED", "beta"},
		{"DOUBLE_QUOTED", "gamma delta"},
		{"SINGLE_QUOTED", "epsilon"},
		{"SPACED", "zeta"},
		{"MISSING", ""},
	}
	for _, tc := range cases {
		if got := ReadFlightdeckEnvKey(dir, tc.key); got != tc.want {
			t.Errorf("ReadFlightdeckEnvKey(%q): got %q, want %q", tc.key, got, tc.want)
		}
	}
}

func TestResolveStringConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("TEST_KEY=from-file\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}
	env := map[string]string{"TEST_KEY": "from-env"}
	getenv := func(k string) string { return env[k] }

	if got := ResolveStringConfig(" from-flag ", dir, "TEST_KEY", "fallback", getenv); got != "from-flag" {
		t.Fatalf("explicit precedence: got %q, want from-flag", got)
	}
	if got := ResolveStringConfig("   ", dir, "TEST_KEY", "fallback", getenv); got != "from-env" {
		t.Fatalf("env precedence: got %q, want from-env", got)
	}
	env["TEST_KEY"] = "  "
	if got := ResolveStringConfig("", dir, "TEST_KEY", "fallback", getenv); got != "from-file" {
		t.Fatalf("file precedence: got %q, want from-file", got)
	}
	if got := ResolveStringConfig("", t.TempDir(), "TEST_KEY", "fallback", getenv); got != "fallback" {
		t.Fatalf("fallback: got %q, want fallback", got)
	}

	t.Setenv("TEST_NIL_GETENV_STR", "from-os-env")
	if got := ResolveStringConfig("", "", "TEST_NIL_GETENV_STR", "fallback", nil); got != "from-os-env" {
		t.Fatalf("nil getenv: got %q, want from-os-env", got)
	}
}

func TestResolveBoolConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("BOOL_KEY=OFF\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}

	falseVal := false
	trueVal := true
	env := map[string]string{"BOOL_KEY": "Yes"}
	getenv := func(k string) string { return env[k] }

	if got := ResolveBoolConfig(&falseVal, dir, "BOOL_KEY", true, getenv); got != false {
		t.Fatalf("explicit false should override env: got %v, want false", got)
	}
	if got := ResolveBoolConfig(&trueVal, dir, "BOOL_KEY", false, getenv); got != true {
		t.Fatalf("explicit true: got %v, want true", got)
	}
	if got := ResolveBoolConfig(nil, dir, "BOOL_KEY", false, getenv); got != true {
		t.Fatalf("env Yes should override file OFF: got %v, want true", got)
	}

	// Invalid env string falls through to .flightdeck.env (OFF -> false).
	env["BOOL_KEY"] = "maybe"
	if got := ResolveBoolConfig(nil, dir, "BOOL_KEY", true, getenv); got != false {
		t.Fatalf("invalid env should fall through to file OFF: got %v, want false", got)
	}

	// Invalid file and env fall through to fallback.
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("BOOL_KEY=invalid\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}
	if got := ResolveBoolConfig(nil, dir, "BOOL_KEY", true, getenv); got != true {
		t.Fatalf("invalid env and file should fall through to fallback: got %v, want true", got)
	}

	for _, raw := range []string{"1", "true", "TRUE", "yes", "on", "On"} {
		env["BOOL_KEY"] = raw
		if !ResolveBoolConfig(nil, "", "BOOL_KEY", false, getenv) {
			t.Errorf("expected %q to parse as true", raw)
		}
	}
	for _, raw := range []string{"0", "false", "FALSE", "no", "off", "Off"} {
		env["BOOL_KEY"] = raw
		if ResolveBoolConfig(nil, "", "BOOL_KEY", true, getenv) {
			t.Errorf("expected %q to parse as false", raw)
		}
	}
}

func TestResolveInt64Config(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("INT_KEY=42\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}
	env := map[string]string{"INT_KEY": "99"}
	getenv := func(k string) string { return env[k] }

	if got := ResolveInt64Config(7, dir, "INT_KEY", 10, getenv); got != 7 {
		t.Fatalf("explicit > 0: got %d, want 7", got)
	}
	if got := ResolveInt64Config(0, dir, "INT_KEY", 10, getenv); got != 99 {
		t.Fatalf("env override: got %d, want 99", got)
	}
	env["INT_KEY"] = "-5"
	if got := ResolveInt64Config(-1, dir, "INT_KEY", 10, getenv); got != 42 {
		t.Fatalf("negative env should fall through to file: got %d, want 42", got)
	}
	env["INT_KEY"] = "not-a-number"
	if got := ResolveInt64Config(0, t.TempDir(), "INT_KEY", 10, getenv); got != 10 {
		t.Fatalf("fallback: got %d, want 10", got)
	}
}

func TestResolveDurationConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".flightdeck.env"), []byte("DUR_KEY=7m\n"), 0o644); err != nil {
		t.Fatalf("write .flightdeck.env: %v", err)
	}
	env := map[string]string{"DUR_KEY": "2m"}
	getenv := func(k string) string { return env[k] }

	explicit := 30 * time.Second
	if got := ResolveDurationConfig(&explicit, dir, "DUR_KEY", 5*time.Minute, false, getenv); got != 30*time.Second {
		t.Fatalf("explicit duration: got %s, want 30s", got)
	}

	zero := time.Duration(0)
	if got := ResolveDurationConfig(&zero, dir, "DUR_KEY", 5*time.Minute, true, getenv); got != 0 {
		t.Fatalf("explicit zero with allowZero=true: got %s, want 0", got)
	}
	if got := ResolveDurationConfig(&zero, dir, "DUR_KEY", 5*time.Minute, false, getenv); got != 2*time.Minute {
		t.Fatalf("explicit zero with allowZero=false should fall through to env: got %s, want 2m", got)
	}

	env["DUR_KEY"] = "-1m"
	if got := ResolveDurationConfig(nil, dir, "DUR_KEY", 5*time.Minute, false, getenv); got != 7*time.Minute {
		t.Fatalf("negative env should fall through to file: got %s, want 7m", got)
	}

	env["DUR_KEY"] = "bad"
	if got := ResolveDurationConfig(nil, t.TempDir(), "DUR_KEY", 5*time.Minute, false, getenv); got != 5*time.Minute {
		t.Fatalf("fallback: got %s, want 5m", got)
	}
}
