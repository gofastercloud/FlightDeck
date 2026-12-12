package telemetry

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNormaliseScopePathAndSymlinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realDir := filepath.Join(root, "real-repo")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	linkDir := filepath.Join(root, "link-repo")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Non-existent nested file under symlinked directory should resolve to realDir.
	deletedFile := filepath.Join(linkDir, "internal", "deleted.go")
	got := NormaliseScopePath(deletedFile)
	want := filepath.Join(NormaliseScopePath(realDir), "internal", "deleted.go")
	if got != want {
		t.Fatalf("NormaliseScopePath(%q) = %q, want %q", deletedFile, got, want)
	}

	if NormaliseScopePath("   ") != "" {
		t.Fatal("expected empty string for whitespace path")
	}

	norm := NewPathNormaliser()
	if n1, n2 := norm.Normalise(deletedFile), norm.Normalise(deletedFile); n1 != n2 || n1 != want {
		t.Fatalf("PathNormaliser mismatch: %q vs %q (want %q)", n1, n2, want)
	}
	var nilNorm *PathNormaliser
	if nilNorm.Normalise(deletedFile) != want {
		t.Fatal("expected nil PathNormaliser to normalise safely")
	}
}

func TestCompactedNormPathsAndWorkdirTouch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	sub := filepath.Join(repo, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	f1 := filepath.Join(sub, "a.go")
	f2 := filepath.Join(sub, "b.go")
	for _, f := range []string{f1, f2} {
		if err := os.WriteFile(f, []byte("package pkg\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}

	norm := NewPathNormaliser()
	compacted := CompactedNormPaths([]string{f2, f1, sub}, norm)
	wantDir := NormaliseScopePath(sub)
	if len(compacted) != 1 || compacted[0] != wantDir {
		t.Fatalf("CompactedNormPaths = %v, want [%s]", compacted, wantDir)
	}

	normWorkdirs := NormaliseWorkdirList([]string{repo, repo})
	if len(normWorkdirs) != 1 {
		t.Fatalf("NormaliseWorkdirList len = %d, want 1", len(normWorkdirs))
	}
	if !NormPathTouchesAny(compacted[0], normWorkdirs) {
		t.Fatalf("expected %s to touch %v", compacted[0], normWorkdirs)
	}
	if !PathTouchesAnyWorkdir(f1, normWorkdirs) {
		t.Fatalf("expected %s to touch %v", f1, normWorkdirs)
	}
	if PathTouchesAnyWorkdir(filepath.Join(root, "other", "x.go"), normWorkdirs) {
		t.Fatal("expected unrelated path not to touch workdir")
	}
}

func TestMetadataScratchAndRepoEditPaths(t *testing.T) {
	t.Parallel()

	brainDir := "/workspace/home/.gemini/antigravity-cli/brain"
	convID := "conv-123"
	workdir := t.TempDir()
	repoFile := filepath.Join(workdir, "internal", "foo.go")

	cases := []struct {
		name string
		path string
		want bool
	}{
		{"empty", "", false},
		{"conv_brain_plan", filepath.Join(brainDir, convID, "plan.md"), false},
		{"other_brain", "/home/dev/.gemini/antigravity-cli/brain/other/notes.md", false},
		{"claude_meta", "/home/dev/.claude/projects/foo/bar.jsonl", false},
		{"tmp_file", "/tmp/scratch.txt", false},
		{"private_tmp", "/private/tmp/scratch.txt", false},
		{"var_folders", "/var/folders/xx/yy/T/out.log", false},
		{"private_var_folders", "/private/var/folders/xx/yy/T/out.log", false},
		{"repo_file", repoFile, true},
	}

	for _, tc := range cases {
		if got := IsRepoEditPathInWorkdir(tc.path, brainDir, convID, workdir); got != tc.want {
			t.Errorf("%s: IsRepoEditPathInWorkdir(%q) = %v, want %v", tc.name, tc.path, got, tc.want)
		}
	}

	if IsRepoEditPath("/tmp/foo.go", brainDir, convID) {
		t.Error("expected /tmp/foo.go to be excluded by IsRepoEditPath")
	}
	if !IsRepoEditPath("/repo/main.go", brainDir, convID) {
		t.Error("expected /repo/main.go to be allowed by IsRepoEditPath")
	}
	if !IsMetadataEditPath("/home/user/.claude/settings.json") {
		t.Error("expected .claude path to be metadata")
	}
	if !IsScratchTempPath("/private/tmp/test") {
		t.Error("expected /private/tmp/test to be scratch")
	}
}

func TestDefaultDirsAndInWindow(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	if got := DefaultBrainDirFromHome(home); got != filepath.Join(home, ".gemini", "antigravity", "brain") {
		t.Fatalf("fallback brain dir = %q", got)
	}
	cliBrain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if got := DefaultBrainDirFromHome(home); got != cliBrain {
		t.Fatalf("cli brain dir = %q, want %q", got, cliBrain)
	}

	env := map[string]string{"BSQ_STATS_CACHE_DIR": "/custom/cache"}
	if got := DefaultCacheDir(func(k string) string { return env[k] }); got != "/custom/cache" {
		t.Fatalf("DefaultCacheDir = %q, want /custom/cache", got)
	}
	env2 := map[string]string{"XDG_CACHE_HOME": "/xdg"}
	if got := DefaultCacheDir(func(k string) string { return env2[k] }); got != filepath.Join("/xdg", "bsq") {
		t.Fatalf("DefaultCacheDir XDG = %q", got)
	}

	now := time.Now().UTC()
	since := now.Add(-1 * time.Hour)
	if !InWindow(now, nil) || !InWindow(time.Time{}, nil) {
		t.Fatal("expected nil since to accept all timestamps")
	}
	if InWindow(time.Time{}, &since) {
		t.Fatal("expected zero timestamp to be excluded when since is set")
	}
	if InWindow(since.Add(-time.Second), &since) {
		t.Fatal("expected timestamp before since to be excluded")
	}
	if !InWindow(since, &since) {
		t.Fatal("expected timestamp equal to since to be included")
	}
}
