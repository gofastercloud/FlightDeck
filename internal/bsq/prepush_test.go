package bsq

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSmartPrePushHook(t *testing.T) {
	hookSrc, err := filepath.Abs(filepath.Join("..", "..", ".githooks", "pre-push"))
	if err != nil {
		t.Fatal(err)
	}
	hookBytes, err := os.ReadFile(hookSrc)
	if err != nil {
		t.Fatalf("read pre-push hook: %v", err)
	}

	setupFakeRepo := func(t *testing.T) (repoDir, logFile, fakeBinDir string) {
		t.Helper()
		repoDir = t.TempDir()
		fakeBinDir = t.TempDir()
		logFile = filepath.Join(t.TempDir(), "go-invocations.log")

		// Fake `go` binary that logs every invocation.
		fakeGo := filepath.Join(fakeBinDir, "go")
		script := "#!/usr/bin/env bash\necho \"$*\" >> " + logFile + "\nexit 0\n"
		if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		// Copy pre-push hook into temp repo.
		if err := os.MkdirAll(filepath.Join(repoDir, ".githooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoDir, ".githooks", "pre-push"), hookBytes, 0o755); err != nil {
			t.Fatal(err)
		}

		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = repoDir
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Test",
				"GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=Test",
				"GIT_COMMITTER_EMAIL=test@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v failed: %v\n%s", args, err, out)
			}
		}

		runGit("init", "-b", "main")
		if err := os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/test\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repoDir, "internal", "foo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoDir, "internal", "foo", "foo.go"), []byte("package foo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", ".")
		runGit("-c", "commit.gpgsign=false", "commit", "-m", "init")
		return repoDir, logFile, fakeBinDir
	}

	runHook := func(t *testing.T, repoDir, fakeBinDir string, extraEnv ...string) string {
		t.Helper()
		cmd := exec.Command("bash", filepath.Join(repoDir, ".githooks", "pre-push"))
		cmd.Dir = repoDir
		env := append(os.Environ(), "PATH="+fakeBinDir+":"+os.Getenv("PATH"))
		env = append(env, extraEnv...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pre-push failed: %v\n%s", err, out)
		}
		return string(out)
	}

	readLog := func(t *testing.T, logFile string) []string {
		t.Helper()
		b, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}

	t.Run("touched package gets -count=1 while untouched uses cache", func(t *testing.T) {
		repoDir, logFile, fakeBinDir := setupFakeRepo(t)
		cmd := exec.Command("git", "checkout", "-b", "feat/x")
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("checkout: %v\n%s", err, out)
		}
		if err := os.WriteFile(filepath.Join(repoDir, "internal", "foo", "foo.go"), []byte("package foo\nfunc X() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"add", "internal/foo/foo.go"},
			{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "touch foo"},
		} {
			c := exec.Command("git", args...)
			c.Dir = repoDir
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}

		runHook(t, repoDir, fakeBinDir)
		lines := readLog(t, logFile)
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, "vet ./...") {
			t.Fatalf("expected go vet ./..., got:\n%s", joined)
		}
		if !strings.Contains(joined, "-count=1 ./internal/foo") {
			t.Fatalf("expected uncached test on ./internal/foo, got:\n%s", joined)
		}
		if strings.Contains(joined, "-count=1 ./...") {
			t.Fatalf("expected cached ./... without -count=1, got:\n%s", joined)
		}
		if !strings.Contains(joined, "test") || !strings.Contains(joined, "./...") {
			t.Fatalf("expected cached go test ./..., got:\n%s", joined)
		}
	})

	t.Run("go.mod change triggers full uncached suite", func(t *testing.T) {
		repoDir, logFile, fakeBinDir := setupFakeRepo(t)
		cmd := exec.Command("git", "checkout", "-b", "feat/gomod")
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("checkout: %v\n%s", err, out)
		}
		if err := os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/test\n\ngo 1.24\n// touched\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"add", "go.mod"},
			{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "touch go.mod"},
		} {
			c := exec.Command("git", args...)
			c.Dir = repoDir
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}

		runHook(t, repoDir, fakeBinDir)
		joined := strings.Join(readLog(t, logFile), "\n")
		if !strings.Contains(joined, "-count=1 ./...") {
			t.Fatalf("expected full -count=1 ./... when go.mod changed, got:\n%s", joined)
		}
	})

	t.Run("BSQ_FULL_TEST=1 triggers full uncached suite", func(t *testing.T) {
		repoDir, logFile, fakeBinDir := setupFakeRepo(t)
		runHook(t, repoDir, fakeBinDir, "BSQ_FULL_TEST=1")
		joined := strings.Join(readLog(t, logFile), "\n")
		if !strings.Contains(joined, "-count=1 ./...") {
			t.Fatalf("expected full -count=1 ./... when BSQ_FULL_TEST=1, got:\n%s", joined)
		}
	})
}
