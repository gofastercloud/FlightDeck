package gate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestAcornCartridge(t *testing.T, baseDir, name, manifestJSON string, personas map[string]string, rubric string) string {
	t.Helper()
	dir := filepath.Join(baseDir, "acorns", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(personas) > 0 {
		pDir := filepath.Join(dir, "personas")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for role, content := range personas {
			if err := os.WriteFile(filepath.Join(pDir, role+".md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rubric != "" {
		if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte(rubric), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func initCleanupTestGitRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}
	runGitTest(t, repoDir, "init", "-b", "main")
	runGitTest(t, repoDir, "config", "user.name", "Test User")
	runGitTest(t, repoDir, "config", "user.email", "test@example.com")

	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitTest(t, repoDir, "add", "README.md")
	runGitTest(t, repoDir, "commit", "-m", "initial commit")
	return repoDir
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func addSquashMergedWorktree(t *testing.T, repoDir, branch, wtPath string) {
	t.Helper()
	runGitTest(t, repoDir, "worktree", "add", "-b", branch, wtPath, "main")
	runGitTest(t, wtPath, "config", "user.name", "Test User")
	runGitTest(t, wtPath, "config", "user.email", "test@example.com")

	featFile := filepath.Join(wtPath, strings.ReplaceAll(branch, "/", "_")+".txt")
	if err := os.WriteFile(featFile, []byte("feature work for "+branch+"\n"), 0o644); err != nil {
		t.Fatalf("write feature file: %v", err)
	}
	runGitTest(t, wtPath, "add", ".")
	runGitTest(t, wtPath, "commit", "-m", "feat: add feature")

	// Simulate squash merge on main (different commit SHA, so git branch -d would fail).
	runGitTest(t, repoDir, "merge", "--squash", branch)
	runGitTest(t, repoDir, "commit", "-m", "feat: squash merge")
}
