package bsq

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildDaemonPATH(t *testing.T) {
	t.Parallel()

	got := BuildDaemonPATH("/Users/alice", "/opt/custom/bin/bsq", "/usr/bin:/opt/homebrew/bin::/custom/tools/")
	want := strings.Join([]string{
		"/Users/alice/.local/bin",
		"/opt/custom/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/custom/tools",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}, string(os.PathListSeparator))

	if got != want {
		t.Fatalf("BuildDaemonPATH() =\n  %q\nwant:\n  %q", got, want)
	}
}

func TestBuildDaemonPATH_EmptyHomeAndBin(t *testing.T) {
	t.Parallel()

	got := BuildDaemonPATH("", "", "")
	want := strings.Join([]string{
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}, string(os.PathListSeparator))
	if got != want {
		t.Fatalf("BuildDaemonPATH(\"\", \"\", \"\") = %q, want %q", got, want)
	}
}

func TestEnsureRuntimePATH(t *testing.T) {
	origPATH := os.Getenv("PATH")
	origHOME := os.Getenv("HOME")
	t.Cleanup(func() {
		_ = os.Setenv("PATH", origPATH)
		_ = os.Setenv("HOME", origHOME)
	})

	home := t.TempDir()
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("PATH", "/usr/bin:/bin")

	got := EnsureRuntimePATH()
	localBin := filepath.Join(home, ".local", "bin")
	if !strings.Contains(got, localBin) {
		t.Fatalf("EnsureRuntimePATH() = %q, expected %q", got, localBin)
	}
	if !strings.Contains(got, "/opt/homebrew/bin") {
		t.Fatalf("EnsureRuntimePATH() = %q, expected /opt/homebrew/bin", got)
	}
	if os.Getenv("PATH") != got {
		t.Fatalf("process PATH = %q, want %q", os.Getenv("PATH"), got)
	}
}

func TestResolveBinaryPath(t *testing.T) {
	t.Parallel()

	t.Run("empty name", func(t *testing.T) {
		t.Parallel()
		if got := ResolveBinaryPath("", "/tmp", "/tmp/bsq", nil); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("finds executable in home local bin", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		localBin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(localBin, "bsq-test-rex")
		if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got := ResolveBinaryPath("bsq-test-rex", home, "", func(string) string { return "" })
		if got != target {
			t.Fatalf("ResolveBinaryPath() = %q, want %q", got, target)
		}
	})

	t.Run("skips non-executable file and directory", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		localBin := filepath.Join(home, ".local", "bin")
		binDir := filepath.Join(home, "custom-bin")
		if err := os.MkdirAll(filepath.Join(localBin, "bsq-test-tool"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		nonExec := filepath.Join(binDir, "bsq-test-tool")
		if err := os.WriteFile(nonExec, []byte("not exec"), 0o644); err != nil {
			t.Fatal(err)
		}
		pathDir := filepath.Join(home, "fallback-bin")
		if err := os.MkdirAll(pathDir, 0o755); err != nil {
			t.Fatal(err)
		}
		validExec := filepath.Join(pathDir, "bsq-test-tool")
		if err := os.WriteFile(validExec, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got := ResolveBinaryPath("bsq-test-tool", home, filepath.Join(binDir, "bsq"), func(k string) string {
			if k == "PATH" {
				return pathDir
			}
			return ""
		})
		if got != validExec {
			t.Fatalf("ResolveBinaryPath() = %q, want %q", got, validExec)
		}
	})
}
