package gate

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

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
		Timeout: 3 * time.Second,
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
