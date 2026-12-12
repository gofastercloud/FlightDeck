package boards

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func parseSingleOSC7501(t *testing.T, seq string) map[string]string {
	t.Helper()
	if !strings.HasPrefix(seq, "\033]7501;") || !strings.HasSuffix(seq, "\033\\") {
		t.Fatalf("unexpected OSC 7501 framing: %q", seq)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\033]7501;"), "\033\\")
	kv := make(map[string]string)
	for _, part := range strings.Split(body, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("malformed pair %q in %q", part, body)
		}
		kv[k] = v
	}
	return kv
}

func TestFormatTestStatusOSC(t *testing.T) {
	t.Parallel()
	t.Run("running", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "RUNNING",
			Cmd:    "go test -timeout 2m ./...",
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "working" || kv["app"] != "bsq-tests" {
			t.Fatalf("unexpected running kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "go test -timeout 2m ./..." {
			t.Fatalf("unexpected running msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("pass", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:   "PASS",
			Duration: 1234 * time.Millisecond,
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "done" || kv["app"] != "bsq-tests" {
			t.Fatalf("unexpected pass kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "PASS (1.2s)" {
			t.Fatalf("unexpected pass msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_dash_fail", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "=== RUN TestFoo\n--- FAIL: TestFoo (0.01s)\n    foo_test.go:10: boom\nFAIL\texample.com/pkg\n",
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "error" || kv["app"] != "bsq-tests" {
			t.Fatalf("unexpected fail kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "--- FAIL: TestFoo (0.01s)" {
			t.Fatalf("unexpected fail msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_fail_prefix", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "ok  \texample.com/a\nFAIL\texample.com/b [build failed]\n",
		})
		kv := parseSingleOSC7501(t, seq)
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "FAIL example.com/b [build failed]" {
			t.Fatalf("unexpected fail msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("error_last_non_empty_line_sanitised", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "compiling...\npanic:\x07 unexpected\teof\n\n",
		})
		kv := parseSingleOSC7501(t, seq)
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "panic: unexpected eof" {
			t.Fatalf("unexpected fallback msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:   "TIMEOUT",
			Duration: 3 * time.Minute,
		})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "blocked" || kv["app"] != "bsq-tests" {
			t.Fatalf("unexpected timeout kv: %v", kv)
		}
		msg, err := base64.StdEncoding.DecodeString(kv["msg"])
		if err != nil || string(msg) != "TIMEOUT (3m0s)" {
			t.Fatalf("unexpected timeout msg: %q err=%v", string(msg), err)
		}
	})

	t.Run("none", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{Status: "NONE"})
		kv := parseSingleOSC7501(t, seq)
		if kv["state"] != "idle" || kv["app"] != "bsq-tests" {
			t.Fatalf("unexpected none kv: %v", kv)
		}
	})
}

func TestDefaultTestTimeoutFor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envFile := filepath.Join(dir, "bsq.env")
	if err := os.WriteFile(envFile, []byte("BSQ_TEST_TIMEOUT=7m\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Env var overrides bsq.env and platform defaults.
	got := bsq.DefaultTestTimeoutFor("linux", "arm64", dir, func(k string) string {
		if k == "BSQ_TEST_TIMEOUT" {
			return "90s"
		}
		return ""
	})
	if got != 90*time.Second {
		t.Fatalf("env override: got %s, want 90s", got)
	}

	// 2. bsq.env overrides platform defaults.
	got = bsq.DefaultTestTimeoutFor("darwin", "arm64", dir, func(string) string { return "" })
	if got != 7*time.Minute {
		t.Fatalf("bsq.env override: got %s, want 7m", got)
	}

	// 3. linux/arm64 defaults to 5m when no env or bsq.env is set.
	emptyDir := t.TempDir()
	got = bsq.DefaultTestTimeoutFor("linux", "arm64", emptyDir, func(string) string { return "" })
	if got != 5*time.Minute {
		t.Fatalf("linux/arm64 default: got %s, want 5m", got)
	}

	// 4. Other platforms default to 3m.
	got = bsq.DefaultTestTimeoutFor("darwin", "arm64", emptyDir, func(string) string { return "" })
	if got != 3*time.Minute {
		t.Fatalf("default: got %s, want 3m", got)
	}
}

func TestRenderTestBoardTimeoutBadge(t *testing.T) {
	t.Parallel()
	out := RenderTestBoard(TestResult{
		Status:   "TIMEOUT",
		Cmd:      "go test ./...",
		Duration: 3 * time.Minute,
	}, time.Now())
	if !strings.Contains(out, "\033[1;33m▲ TIMEOUT\033[0m") {
		t.Fatalf("expected amber TIMEOUT badge in output:\n%s", out)
	}
	if strings.Contains(out, "● FAIL") {
		t.Fatalf("did not expect red FAIL badge in TIMEOUT output:\n%s", out)
	}
}

func TestRunTestBoardTimeoutExit124(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var buf bytes.Buffer
	code := RunTestBoard(dir, "sleep 2", 50*time.Millisecond, 100*time.Millisecond, true, &buf)
	if code != 124 {
		t.Fatalf("exit code = %d, want 124; output:\n%s", code, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "▲ TIMEOUT") {
		t.Fatalf("expected TIMEOUT badge in output:\n%s", out)
	}
	if !strings.Contains(out, "[bsq] test command timed out after 100ms") {
		t.Fatalf("expected timeout message in output:\n%s", out)
	}
}

func TestRunTestBoardGreenfieldGoMod(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/greenfield\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// .git and vendor .go files must be ignored when checking for repo Go sources.
	for _, sub := range []string{".git", "vendor"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "ignored.go"), []byte("package ignored\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var buf bytes.Buffer
	code := RunTestBoard(dir, "", 50*time.Millisecond, 10*time.Second, true, &buf)
	if code != 0 {
		t.Fatalf("greenfield go.mod exit code = %d, want 0; output:\n%s", code, buf.String())
	}
	out := buf.String()
	if strings.Contains(out, "● FAIL") {
		t.Fatalf("did not expect FAIL for greenfield go.mod:\n%s", out)
	}
	if !strings.Contains(out, "○ NO TEST RUNNER") || !strings.Contains(out, "no Go files yet") {
		t.Fatalf("expected NONE / no Go files yet output, got:\n%s", out)
	}

	// Adding a real .go test file triggers go test and reports PASS.
	if err := os.WriteFile(filepath.Join(dir, "main_test.go"), []byte("package greenfield\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	code = RunTestBoard(dir, "", 50*time.Millisecond, 30*time.Second, true, &buf)
	if code != 0 {
		t.Fatalf("with main_test.go exit code = %d, want 0; output:\n%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "● PASS") {
		t.Fatalf("expected PASS once .go file is added, got:\n%s", buf.String())
	}
}

func TestIsNoGoPackagesOutput(t *testing.T) {
	t.Parallel()
	if !isNoGoPackagesOutput("go: warning: \"./...\" matched no packages\n") {
		t.Fatal("expected matched no packages to be detected")
	}
	if !isNoGoPackagesOutput("no packages to test\n") {
		t.Fatal("expected no packages to test to be detected")
	}
	if isNoGoPackagesOutput("FAIL\texample.com/pkg [build failed]\n") {
		t.Fatal("did not expect build failure to match no-packages check")
	}
}

func decodeOSCField(t *testing.T, kv map[string]string, key string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(kv[key])
	if err != nil {
		t.Fatalf("decode %s %q: %v", key, kv[key], err)
	}
	return string(raw)
}

func TestFormatTestStatusOSC_TitleMetadata(t *testing.T) {
	t.Parallel()
	runAt := time.Date(2026, 12, 10, 1, 35, 0, 0, time.UTC)

	t.Run("pass_with_lastrun", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:   "PASS",
			Duration: 1500 * time.Millisecond,
			LastRun:  runAt,
		})
		kv := parseSingleOSC7501(t, seq)
		title := decodeOSCField(t, kv, "title")
		if title != "at=2026-12-10T01:35:00Z" {
			t.Fatalf("title = %q, want at=2026-12-10T01:35:00Z", title)
		}
		if len(title) > 192 {
			t.Fatalf("title length %d > 192", len(title))
		}
	})

	t.Run("fail_single_pkg", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:  "FAIL",
			LastRun: runAt,
			Output:  "--- FAIL: TestFoo (0.01s)\nFAIL\tgithub.com/org/repo/pkg/foo\t0.12s\n",
		})
		kv := parseSingleOSC7501(t, seq)
		title := decodeOSCField(t, kv, "title")
		want := "at=2026-12-10T01:35:00Z;fail=pkg/foo"
		if title != want {
			t.Fatalf("title = %q, want %q", title, want)
		}
	})

	t.Run("fail_multi_pkg_dedup", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:  "FAIL",
			LastRun: runAt,
			Output: strings.Join([]string{
				"FAIL\tgithub.com/org/repo/pkg/foo\t0.12s",
				"FAIL\tgithub.com/org/repo/pkg/foo [build failed]",
				"FAIL\tgithub.com/org/repo/pkg/bar\t0.05s",
				"FAIL\tgithub.com/org/repo/cmd/app\t0.08s",
			}, "\n"),
		})
		kv := parseSingleOSC7501(t, seq)
		title := decodeOSCField(t, kv, "title")
		want := "at=2026-12-10T01:35:00Z;fail=pkg/foo (+2)"
		if title != want {
			t.Fatalf("title = %q, want %q", title, want)
		}
	})

	t.Run("fail_fallback_to_test_name", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status: "FAIL",
			Output: "=== RUN TestFoo\n--- FAIL: TestFoo (0.01s)\n    boom\n",
		})
		kv := parseSingleOSC7501(t, seq)
		title := decodeOSCField(t, kv, "title")
		if title != "fail=TestFoo" {
			t.Fatalf("title = %q, want fail=TestFoo", title)
		}
	})

	t.Run("fail_pytest_target", func(t *testing.T) {
		seq := FormatTestStatusOSC(TestResult{
			Status:  "FAIL",
			LastRun: runAt,
			Output:  "FAILED tests/test_auth.py::test_login - AssertionError\n",
		})
		kv := parseSingleOSC7501(t, seq)
		title := decodeOSCField(t, kv, "title")
		want := "at=2026-12-10T01:35:00Z;fail=tests/test_auth.py"
		if title != want {
			t.Fatalf("title = %q, want %q", title, want)
		}
	})
}
