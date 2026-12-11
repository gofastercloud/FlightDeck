package acorn

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeValidAcornTree(t *testing.T, dir, name, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "personas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills", "custom-check"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "` + name + `",
  "version": "` + version + `",
  "description": "Test third-party acorn",
  "artifact_mode": "code",
  "grant_defaults": {
    "allowed_write_globs": ["internal/**", "docs/*.md"],
    "locked_globs": ["go.mod"]
  },
  "verify": {
    "layer1_commands": [
      {
        "name": "go-vet",
        "command": "go",
        "args": ["vet", "./..."],
        "severity": "blocking"
      }
    ]
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "personas", "builder.md"), []byte("# Builder\nKeep changes minimal.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte("# Rubric\n1. Check correctness.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "custom-check", "SKILL.md"), []byte("---\nname: custom-check\ndescription: Custom check\n---\n\nCheck things.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test Author",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test Author",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestUserAcornsDir(t *testing.T) {
	dir, err := UserAcornsDir(InstallOptions{XDGConfigHome: "/tmp/xdg-cfg"})
	if err != nil {
		t.Fatalf("UserAcornsDir(XDG): %v", err)
	}
	if dir != "/tmp/xdg-cfg/bsq/acorns" {
		t.Fatalf("got %q, want /tmp/xdg-cfg/bsq/acorns", dir)
	}

	dir2, err := UserAcornsDir(InstallOptions{
		HomeDir: "/tmp/home-user",
		Getenv:  func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("UserAcornsDir(HomeDir): %v", err)
	}
	if dir2 != "/tmp/home-user/.config/bsq/acorns" {
		t.Fatalf("got %q, want /tmp/home-user/.config/bsq/acorns", dir2)
	}

	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := UserAcornsDir(InstallOptions{Getenv: func(string) string { return "" }}); err == nil {
		t.Fatal("expected error when neither XDG_CONFIG_HOME nor HOME is set")
	}
}

func TestVerifyPath_ValidAndFailClosedRejections(t *testing.T) {
	t.Run("valid cartridge", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "sample-pack", "0.1.0")
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if !rep.Passed {
			t.Fatalf("expected Passed=true, got issues: %+v", rep.Issues)
		}
		if rep.Name != "sample-pack" || rep.Version != "0.1.0" || rep.PersonaCount != 1 || rep.SkillCount != 1 {
			t.Fatalf("unexpected report summary: %+v", rep)
		}
	})

	t.Run("rejects symlink in tree", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "sym-pack", "0.1.0")
		outside := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "personas", "cos.md")); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep.Passed {
			t.Fatal("expected Passed=false for symlink")
		}
		assertHasIssueCode(t, rep, "symlink_forbidden")
	})

	t.Run("rejects .git directory", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "git-pack", "0.1.0")
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep.Passed {
			t.Fatal("expected Passed=false for .git directory")
		}
		assertHasIssueCode(t, rep, "git_dir_forbidden")
	})

	t.Run("rejects unknown fields in acorn.json", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "bad-json", "0.1.0")
		if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(`{"name":"bad-json","unknown_field":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep.Passed {
			t.Fatal("expected Passed=false for unknown JSON field")
		}
		assertHasIssueCode(t, rep, "manifest_invalid")
	})

	t.Run("rejects credential globs in allowed_write_globs and locked_globs", func(t *testing.T) {
		credGlobs := []string{"~/.ssh/*", ".ssh/config", "~/.aws/credentials", ".env", ".env*", "/etc/shadow", "**/id_rsa", "id_ed25519*"}
		for _, cg := range credGlobs {
			dir := t.TempDir()
			writeValidAcornTree(t, dir, "cred-pack", "0.1.0")
			manifest := `{"name":"cred-pack","grant_defaults":{"allowed_write_globs":["` + cg + `"]}}`
			if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			rep, err := VerifyPath(dir)
			if err != nil {
				t.Fatalf("VerifyPath: %v", err)
			}
			if rep.Passed {
				t.Fatalf("expected Passed=false for credential glob %q", cg)
			}
			assertHasIssueCode(t, rep, "credential_glob_forbidden")
		}
	})

	t.Run("rejects raw shell -c and path traversal in layer1_commands", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "shell-pack", "0.1.0")
		manifest := `{
  "name": "shell-pack",
  "verify": {
    "layer1_commands": [
      {"name": "bad-sh", "command": "sh", "args": ["-c", "echo pwn"]},
      {"name": "bad-rel", "command": "../evil", "args": ["../../etc/passwd"]}
    ]
  }
}`
		if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep.Passed {
			t.Fatal("expected Passed=false for unsafe layer1_commands")
		}
		assertHasIssueCode(t, rep, "unsafe_layer1_command")
	})

	t.Run("rejects oversized and non-UTF-8 files", func(t *testing.T) {
		dir := t.TempDir()
		writeValidAcornTree(t, dir, "bad-utf8", "0.1.0")
		if err := os.WriteFile(filepath.Join(dir, "personas", "cto.md"), []byte{0xff, 0xfe, 0xfd}, 0o644); err != nil {
			t.Fatal(err)
		}
		rep, err := VerifyPath(dir)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep.Passed {
			t.Fatal("expected Passed=false for non-UTF-8 persona")
		}
		assertHasIssueCode(t, rep, "persona_invalid")

		dir2 := t.TempDir()
		writeValidAcornTree(t, dir2, "oversized", "0.1.0")
		big := strings.Repeat("a", MaxRubricBytes+1)
		if err := os.WriteFile(filepath.Join(dir2, "critic-rubric.md"), []byte(big), 0o644); err != nil {
			t.Fatal(err)
		}
		rep2, err := VerifyPath(dir2)
		if err != nil {
			t.Fatalf("VerifyPath: %v", err)
		}
		if rep2.Passed {
			t.Fatal("expected Passed=false for oversized rubric")
		}
		assertHasIssueCode(t, rep2, "rubric_invalid")
	})
}

func TestInstall_LocalDir_NoClobber_Force_AndRemove(t *testing.T) {
	ctx := context.Background()
	xdg := t.TempDir()
	opts := InstallOptions{XDGConfigHome: xdg}

	srcDir := t.TempDir()
	writeValidAcornTree(t, srcDir, "my-acorn", "1.0.0")
	// Include a .git dir in local source to verify it is stripped during install.
	if err := os.MkdirAll(filepath.Join(srcDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Install(ctx, srcDir, opts)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Name != "my-acorn" || res.Version != "1.0.0" || !res.Report.Passed {
		t.Fatalf("unexpected InstallResult: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(res.InstallDir, ".git")); !os.IsNotExist(err) {
		t.Fatal("expected .git to be stripped from installed acorn")
	}

	// VerifyInstalled and Load both succeed.
	vrep, err := VerifyInstalled("my-acorn", LoadOptions{XDGConfigHome: xdg})
	if err != nil || !vrep.Passed || vrep.Source != SourceUser {
		t.Fatalf("VerifyInstalled: rep=%+v err=%v", vrep, err)
	}
	loaded, err := Load("my-acorn", LoadOptions{XDGConfigHome: xdg})
	if err != nil || loaded.Manifest.Version != "1.0.0" {
		t.Fatalf("Load: loaded=%+v err=%v", loaded, err)
	}

	// No-clobber without Force.
	if _, err := Install(ctx, srcDir, opts); err == nil {
		t.Fatal("expected error when reinstalling without Force")
	}

	// Force overwrite succeeds with updated version.
	writeValidAcornTree(t, srcDir, "my-acorn", "1.1.0")
	optsForce := InstallOptions{XDGConfigHome: xdg, Force: true}
	res2, err := Install(ctx, srcDir, optsForce)
	if err != nil {
		t.Fatalf("Install with Force: %v", err)
	}
	if res2.Version != "1.1.0" {
		t.Fatalf("expected version 1.1.0, got %q", res2.Version)
	}

	// Remove refuses built-in cartridge.
	if _, err := Remove("hostmaster", opts); err == nil {
		t.Fatal("expected Remove to refuse built-in cartridge")
	}
	// Remove refuses invalid name.
	if _, err := Remove("../evil", opts); err == nil {
		t.Fatal("expected Remove to reject invalid name")
	}

	// Remove deletes user-tier cartridge.
	removedPath, err := Remove("my-acorn", opts)
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(removedPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed", removedPath)
	}
}

func TestInstall_GitRepoTagAndSHAPins(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available (#281)")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	ctx := context.Background()
	repoDir := t.TempDir()
	runGitTest(t, repoDir, "init", "-b", "main")
	writeValidAcornTree(t, repoDir, "git-pinned", "0.1.0")
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "v0.1.0")
	sha1 := runGitTest(t, repoDir, "rev-parse", "HEAD")
	runGitTest(t, repoDir, "tag", "v0.1.0")

	// Second commit on main with v0.2.0.
	writeValidAcornTree(t, repoDir, "git-pinned", "0.2.0")
	runGitTest(t, repoDir, "add", ".")
	runGitTest(t, repoDir, "commit", "-m", "v0.2.0")

	// Install pinned @v0.1.0 tag.
	xdgTag := t.TempDir()
	resTag, err := Install(ctx, repoDir+"@v0.1.0", InstallOptions{XDGConfigHome: xdgTag})
	if err != nil {
		t.Fatalf("Install @v0.1.0: %v", err)
	}
	if resTag.Version != "0.1.0" || resTag.Ref != "v0.1.0" {
		t.Fatalf("expected 0.1.0 @ v0.1.0, got %+v", resTag)
	}
	if _, err := os.Stat(filepath.Join(resTag.InstallDir, ".git")); !os.IsNotExist(err) {
		t.Fatal("expected .git stripped after git install")
	}

	// Install pinned @sha commit.
	xdgSHA := t.TempDir()
	resSHA, err := Install(ctx, repoDir+"@"+sha1, InstallOptions{XDGConfigHome: xdgSHA})
	if err != nil {
		t.Fatalf("Install @sha: %v", err)
	}
	if resSHA.Version != "0.1.0" || resSHA.Ref != sha1 {
		t.Fatalf("expected 0.1.0 @ %s, got %+v", sha1, resSHA)
	}
}

func TestInstall_FailClosedCleansStagingAndRejectsDangerousSources(t *testing.T) {
	ctx := context.Background()
	xdg := t.TempDir()
	opts := InstallOptions{XDGConfigHome: xdg}

	// Dangerous schemes and option injection.
	badSources := []string{
		"",
		"--upload-pack=evil",
		"ext::sh -c id",
		"fd::1",
		"http://example.com/acorn.git",
		"https://github.com/org/repo@--evil",
		"https://github.com/org/repo@",
	}
	for _, src := range badSources {
		if _, err := Install(ctx, src, opts); err == nil {
			t.Fatalf("expected Install(%q) to fail", src)
		}
	}

	// Failing verification leaves zero staging dirs and zero installed files.
	badDir := t.TempDir()
	writeValidAcornTree(t, badDir, "evil-acorn", "0.1.0")
	if err := os.WriteFile(filepath.Join(badDir, "acorn.json"), []byte(`{"name":"evil-acorn","grant_defaults":{"allowed_write_globs":["~/.ssh/*"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, badDir, opts); err == nil {
		t.Fatal("expected Install to fail verification for ~/.ssh/*")
	}
	entries, err := os.ReadDir(filepath.Join(xdg, "bsq", "acorns"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty user acorns dir after failed install, got %d entries", len(entries))
	}
}

func TestSplitGitSourceAndRef(t *testing.T) {
	cases := []struct {
		in      string
		wantURL string
		wantRef string
		wantErr bool
	}{
		{"https://github.com/org/repo", "https://github.com/org/repo", "", false},
		{"https://github.com/org/repo@v1.2.3", "https://github.com/org/repo", "v1.2.3", false},
		{"https://user@github.com/org/repo", "https://user@github.com/org/repo", "", false},
		{"ssh://git@github.com/org/repo@deadbeef", "ssh://git@github.com/org/repo", "deadbeef", false},
		{"git@github.com:org/repo", "git@github.com:org/repo", "", false},
		{"git@github.com:org/repo@v1.0.0", "git@github.com:org/repo", "v1.0.0", false},
		{"git@github.com:org/repo@-badref", "", "", true},
	}
	for _, tc := range cases {
		u, r, err := splitGitSourceAndRef(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("splitGitSourceAndRef(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if !tc.wantErr && (u != tc.wantURL || r != tc.wantRef) {
			t.Fatalf("splitGitSourceAndRef(%q) = (%q, %q), want (%q, %q)", tc.in, u, r, tc.wantURL, tc.wantRef)
		}
	}
}

func TestVerifyPath_RejectsBlankAndMalformedModels(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
	}{
		{
			name:     "empty worker model",
			manifest: `{"name":"bad-model","models":{"worker":""}}`,
		},
		{
			name:     "whitespace critic model",
			manifest: `{"name":"bad-model","models":{"critic":"   "}}`,
		},
		{
			name:     "leading space cos model",
			manifest: `{"name":"bad-model","models":{"cos":" gemini-4-neon-medium"}}`,
		},
		{
			name:     "shell injection in cto model",
			manifest: `{"name":"bad-model","models":{"cto":"gemini-4-neon-high;rm -rf /"}}`,
		},
		{
			name:     "path traversal in worker model",
			manifest: `{"name":"bad-model","models":{"worker":"../evil"}}`,
		},
		{
			name:     "newline in critic model",
			manifest: `{"name":"bad-model","models":{"critic":"foo\nbar"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "bad-model")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(tc.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			rep, err := VerifyPath(dir)
			if err != nil {
				t.Fatalf("VerifyPath error: %v", err)
			}
			if rep.Passed {
				t.Fatalf("expected VerifyPath to fail for %s, got passed=true", tc.name)
			}
			assertHasIssueCode(t, rep, "manifest_invalid")
		})
	}

	t.Run("all builtin cartridges pass VerifyInstalled", func(t *testing.T) {
		opts := LoadOptions{XDGConfigHome: t.TempDir(), HomeDir: t.TempDir()}
		for _, name := range []string{"software-architect", "threat-model", "devops", "hostmaster", "press", "studio", "web-agency"} {
			rep, err := VerifyInstalled(name, opts)
			if err != nil {
				t.Fatalf("VerifyInstalled(%q) error = %v", name, err)
			}
			if !rep.Passed {
				t.Fatalf("VerifyInstalled(%q) failed: %+v", name, rep.Issues)
			}
		}
	})
}

func assertHasIssueCode(t *testing.T, rep VerifyReport, code string) {
	t.Helper()
	for _, iss := range rep.Issues {
		if iss.Code == code && iss.Severity == SeverityBlocking {
			return
		}
	}
	t.Fatalf("expected BLOCKING issue code %q, got %+v", code, rep.Issues)
}
