package bsq

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// PrimaryEnvFileName is the canonical visible repository/project environment file name.
const PrimaryEnvFileName = "bsq.env"

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

// LookupEnv reads key using getenv (or os.Getenv when nil) and trims whitespace.
func LookupEnv(getenv func(string) string, key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	return strings.TrimSpace(resolveGetenv(getenv)(key))
}

// RepoEnvFileNames returns the repository environment file names in precedence order:
// bsq.env > .bsq.env.
func RepoEnvFileNames() []string {
	return []string{PrimaryEnvFileName, ".bsq.env"}
}

func readEnvFileKey(envPath, key string) string {
	if strings.TrimSpace(key) == "" {
		return ""
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
		}
		eqIdx := strings.IndexByte(line, '=')
		if eqIdx <= 0 {
			continue
		}
		if strings.TrimSpace(line[:eqIdx]) != key {
			continue
		}
		val := strings.TrimSpace(line[eqIdx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

// ReadEnvFileKey reads an exact KEY=VALUE entry from an explicit env file path.
// It supports `#` comments, an optional `export ` prefix, and single/double quotes.
func ReadEnvFileKey(path, key string) string {
	path = strings.TrimSpace(path)
	key = strings.TrimSpace(key)
	if path == "" || key == "" {
		return ""
	}
	return readEnvFileKey(path, key)
}

// ReadRepoEnvKey reads an exact KEY=VALUE entry from the highest-precedence
// repository env file in workdir (bsq.env > .bsq.env).
// It supports `#` comments, an optional `export ` prefix, and single/double quotes.
// Returns "" if workdir is empty, no env file is present, or the key is absent.
func ReadRepoEnvKey(workdir, key string) string {
	if strings.TrimSpace(workdir) == "" || strings.TrimSpace(key) == "" {
		return ""
	}
	for _, filename := range RepoEnvFileNames() {
		if v := readEnvFileKey(filepath.Join(workdir, filename), key); v != "" {
			return v
		}
	}
	return ""
}

// EnsureGitInfoExclude appends pattern to the repository's info/exclude file
// resolved via `git -C <worktreeRoot> rev-parse --git-path info/exclude`.
func EnsureGitInfoExclude(worktreeRoot, pattern string) error {
	return ensureGitInfoExclude(worktreeRoot, pattern, false)
}

// EnsureGitInfoExcludeOptional behaves like EnsureGitInfoExclude, but returns nil
// when worktreeRoot is not a Git repository or worktree.
func EnsureGitInfoExcludeOptional(worktreeRoot, pattern string) error {
	return ensureGitInfoExclude(worktreeRoot, pattern, true)
}

func ensureGitInfoExclude(worktreeRoot, pattern string, ignoreNonRepo bool) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil
	}
	cmd := exec.Command("git", "-C", worktreeRoot, "rev-parse", "--git-path", "info/exclude")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ignoreNonRepo {
			return nil
		}
		return fmt.Errorf("git rev-parse --git-path info/exclude in %q: %w (%s)", worktreeRoot, err, strings.TrimSpace(stderr.String()))
	}

	excludePath := strings.TrimSpace(stdout.String())
	if excludePath == "" {
		if ignoreNonRepo {
			return nil
		}
		return fmt.Errorf("git rev-parse --git-path info/exclude returned empty path for %q", worktreeRoot)
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(worktreeRoot, excludePath)
	}

	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("create git info dir for %s: %w", excludePath, err)
	}

	existing, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", excludePath, err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}

	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		buf.WriteByte('\n')
	}
	buf.WriteString(pattern)
	buf.WriteByte('\n')

	if err := os.WriteFile(excludePath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", excludePath, err)
	}
	return nil
}
