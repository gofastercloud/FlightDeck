package bsq

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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
	got := defaultTestTimeoutFor("linux", "arm64", dir, func(k string) string {
		if k == "BSQ_TEST_TIMEOUT" {
			return "90s"
		}
		return ""
	})
	if got != 90*time.Second {
		t.Fatalf("env override: got %s, want 90s", got)
	}

	// 2. bsq.env overrides platform defaults.
	got = defaultTestTimeoutFor("darwin", "arm64", dir, func(string) string { return "" })
	if got != 7*time.Minute {
		t.Fatalf("bsq.env override: got %s, want 7m", got)
	}

	// 3. linux/arm64 defaults to 5m when no env or bsq.env is set.
	emptyDir := t.TempDir()
	got = defaultTestTimeoutFor("linux", "arm64", emptyDir, func(string) string { return "" })
	if got != 5*time.Minute {
		t.Fatalf("linux/arm64 default: got %s, want 5m", got)
	}

	// 4. Other platforms default to 3m.
	got = defaultTestTimeoutFor("darwin", "arm64", emptyDir, func(string) string { return "" })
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

func TestRunCheck_PassFailAndEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	passRes := RunCheck(context.Background(), `printf "hello %s\n" "$FD_CHECK_ENV"`, CheckRunOptions{
		Workdir: dir,
		Timeout: 5 * time.Second,
		Env:     []string{"FD_CHECK_ENV=world"},
	})
	if !passRes.Passed || passRes.ExitCode != 0 || passRes.TimedOut || passRes.BuildFailed {
		t.Fatalf("unexpected pass result: %+v", passRes)
	}
	if passRes.Output != "hello world\n" {
		t.Fatalf("Output = %q, want %q", passRes.Output, "hello world\n")
	}
	if !strings.HasPrefix(passRes.Summary, "PASS (") {
		t.Fatalf("Summary = %q, want PASS (...)", passRes.Summary)
	}

	failRes := RunCheck(context.Background(), `printf "=== RUN TestBar\n--- FAIL: TestBar (0.01s)\nFAIL\tgithub.com/org/repo/pkg/bar\t0.02s\n"; exit 2`, CheckRunOptions{
		Workdir: dir,
		Timeout: 5 * time.Second,
	})
	if failRes.Passed || failRes.ExitCode != 2 || failRes.TimedOut || failRes.BuildFailed {
		t.Fatalf("unexpected fail result: %+v", failRes)
	}
	if failRes.Summary != "--- FAIL: TestBar (0.01s)" {
		t.Fatalf("Summary = %q, want %q", failRes.Summary, "--- FAIL: TestBar (0.01s)")
	}
	if failRes.FailingPkgs != "pkg/bar" {
		t.Fatalf("FailingPkgs = %q, want pkg/bar", failRes.FailingPkgs)
	}
}

func TestRunCheck_OutputTruncationTailPreserved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	longOut := strings.Repeat("A", 100) + "TAIL-END-MARKER\n"
	res := RunCheck(context.Background(), "ignored", CheckRunOptions{
		Workdir:        dir,
		MaxOutputBytes: 24,
		Runner: func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error) {
			return []byte(longOut), 0, nil
		},
	})
	if !res.Truncated {
		t.Fatal("expected Truncated=true")
	}
	if len(res.Output) > 24 {
		t.Fatalf("len(Output) = %d, want <= 24", len(res.Output))
	}
	if !strings.HasSuffix(res.Output, "TAIL-END-MARKER\n") {
		t.Fatalf("expected tail preserved, got %q", res.Output)
	}
}

func TestRunCheck_TimeoutAndProcessGroupCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	pidTmp := pidFile + ".tmp"
	cmd := "sleep 30 & pid=$!; echo \"$pid\" > " + strconv.Quote(pidTmp) + " && mv " + strconv.Quote(pidTmp) + " " + strconv.Quote(pidFile) + "; wait"

	res := RunCheck(context.Background(), cmd, CheckRunOptions{
		Workdir: dir,
		Timeout: 1 * time.Second,
	})
	if res.Passed || !res.TimedOut || res.ExitCode != 124 {
		t.Fatalf("unexpected timeout result: %+v", res)
	}
	if !strings.HasPrefix(res.Summary, "TIMEOUT (") {
		t.Fatalf("Summary = %q, want TIMEOUT (...)", res.Summary)
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(rawPID), err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if err == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child process %d survived process-group timeout kill", pid)
}

func TestRunChecks_FailFastVsRunAll(t *testing.T) {
	t.Parallel()
	cmds := []string{"check-1", "check-2", "check-3"}
	makeRunner := func(executed *[]string) func(context.Context, string, string, []string) ([]byte, int, error) {
		return func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error) {
			*executed = append(*executed, cmdStr)
			if cmdStr == "check-2" {
				return []byte("boom\n"), 1, nil
			}
			return []byte("ok\n"), 0, nil
		}
	}

	var execFast []string
	resFast, okFast := RunChecks(context.Background(), cmds, CheckRunOptions{
		FailFast: true,
		Runner:   makeRunner(&execFast),
	})
	if okFast {
		t.Fatal("expected okFast=false")
	}
	if !reflect.DeepEqual(execFast, []string{"check-1", "check-2"}) || len(resFast) != 2 {
		t.Fatalf("fail-fast executed=%v len=%d, want [check-1 check-2]", execFast, len(resFast))
	}

	var execAll []string
	resAll, okAll := RunChecks(context.Background(), cmds, CheckRunOptions{
		FailFast: false,
		Runner:   makeRunner(&execAll),
	})
	if okAll {
		t.Fatal("expected okAll=false")
	}
	if !reflect.DeepEqual(execAll, cmds) || len(resAll) != 3 {
		t.Fatalf("run-all executed=%v len=%d, want %v", execAll, len(resAll), cmds)
	}

	resPass, okPass := RunChecks(context.Background(), []string{"ok-1", "ok-2"}, CheckRunOptions{
		Runner: func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error) {
			return []byte("ok\n"), 0, nil
		},
	})
	if !okPass || len(resPass) != 2 {
		t.Fatalf("expected all pass, got ok=%v len=%d", okPass, len(resPass))
	}
}

func TestIsBuildFailureOutput(t *testing.T) {
	t.Parallel()
	compileFailures := []string{
		"FAIL\texample.com/pkg [build failed]\n",
		"FAIL\texample.com/pkg [setup failed]\n",
		"main.go:3:8: cannot find package \"example.com/missing\"\n",
		"foo.go:10:2: syntax error: unexpected newline, expecting }\n",
		"foo.go:14:9: undefined: MissingSymbol\n",
		"compile error: type mismatch\n",
	}
	for _, out := range compileFailures {
		if !IsBuildFailureOutput(out) {
			t.Fatalf("expected IsBuildFailureOutput=true for %q", out)
		}
	}

	testAssertionFailures := []string{
		"=== RUN TestFoo\n--- FAIL: TestFoo (0.01s)\n    foo_test.go:10: expected 1, got 2\nFAIL\texample.com/pkg\t0.02s\n",
		"FAILED tests/test_auth.py::test_login - AssertionError: 401 != 200\n",
	}
	for _, out := range testAssertionFailures {
		if IsBuildFailureOutput(out) {
			t.Fatalf("expected IsBuildFailureOutput=false for assertion failure %q", out)
		}
	}

	buildRes := RunCheck(context.Background(), "go test ./...", CheckRunOptions{
		Runner: func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error) {
			return []byte("foo.go:14:9: undefined: NewAPI\nFAIL\texample.com/pkg [build failed]\n"), 1, nil
		},
	})
	if !buildRes.BuildFailed || buildRes.Passed {
		t.Fatalf("expected BuildFailed=true and Passed=false, got %+v", buildRes)
	}
}

func TestDefaultMQChecks(t *testing.T) {
	t.Parallel()
	emptyDir := t.TempDir()
	if got := DefaultMQChecks(emptyDir); got != nil {
		t.Fatalf("empty dir: got %v, want nil", got)
	}

	goDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantGo := []string{"go vet ./...", "go test -race -count=1 ./..."}
	if got := DefaultMQChecks(goDir); !reflect.DeepEqual(got, wantGo) {
		t.Fatalf("go repo: got %v, want %v", got, wantGo)
	}

	makeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(makeDir, "Makefile"), []byte("test:\n\techo ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultMQChecks(makeDir); !reflect.DeepEqual(got, []string{"make test"}) {
		t.Fatalf("Makefile repo: got %v, want [make test]", got)
	}
}
