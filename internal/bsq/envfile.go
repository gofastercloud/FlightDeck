package bsq

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PrimaryEnvFileName is the canonical visible repository/project environment file name.
const PrimaryEnvFileName = "bsq.env"

// FirstNonEmpty returns the first non-empty trimmed string in vals.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// ResolveGetenv returns getenv if non-nil, else os.Getenv.
func ResolveGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

// LookupEnv reads key using getenv (or os.Getenv when nil) and trims whitespace.
func LookupEnv(getenv func(string) string, key string) string {
	if key = strings.TrimSpace(key); key == "" {
		return ""
	}
	return strings.TrimSpace(ResolveGetenv(getenv)(key))
}

// RepoEnvFileNames returns the repository environment file names in precedence order: bsq.env > .bsq.env.
func RepoEnvFileNames() []string { return []string{PrimaryEnvFileName, ".bsq.env"} }

// parseEnvAssignment parses a non-comment env line into optional "export " prefix, key, and raw value.
func parseEnvAssignment(rawLine string) (exportPrefix, key, rawVal string, ok bool) {
	line := strings.TrimSpace(rawLine)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", "", false
	}
	if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		exportPrefix = "export "
		line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
	}
	k, v, found := strings.Cut(line, "=")
	k = strings.TrimSpace(k)
	if !found || k == "" {
		return "", "", "", false
	}
	return exportPrefix, k, v, true
}

// ReadEnvFileKey reads an exact KEY=VALUE entry from an explicit env file path.
func ReadEnvFileKey(path, key string) string {
	path, key = strings.TrimSpace(path), strings.TrimSpace(key)
	if path == "" || key == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		_, k, rawVal, ok := parseEnvAssignment(rawLine)
		if !ok || k != key {
			continue
		}
		val := strings.TrimSpace(rawVal)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

// ReadRepoEnvKey reads an exact KEY=VALUE entry from bsq.env or .bsq.env in workdir.
func ReadRepoEnvKey(workdir, key string) string {
	if strings.TrimSpace(workdir) == "" || strings.TrimSpace(key) == "" {
		return ""
	}
	for _, filename := range RepoEnvFileNames() {
		if v := ReadEnvFileKey(filepath.Join(workdir, filename), key); v != "" {
			return v
		}
	}
	return ""
}

// EnsureGitInfoExclude appends pattern to the repository's info/exclude file.
func EnsureGitInfoExclude(worktreeRoot, pattern string) error {
	return ensureGitInfoExclude(worktreeRoot, pattern, false)
}

// EnsureGitInfoExcludeOptional behaves like EnsureGitInfoExclude, returning nil outside a Git repo.
func EnsureGitInfoExcludeOptional(worktreeRoot, pattern string) error {
	return ensureGitInfoExclude(worktreeRoot, pattern, true)
}

func ensureGitInfoExclude(worktreeRoot, pattern string, ignoreNonRepo bool) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil
	}
	out, err := RunGitOutput(context.Background(), worktreeRoot, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		if ignoreNonRepo {
			return nil
		}
		return fmt.Errorf("git rev-parse --git-path info/exclude in %q: %w", worktreeRoot, err)
	}
	excludePath := strings.TrimSpace(out)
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
	buf.WriteString(pattern + "\n")
	if err := os.WriteFile(excludePath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", excludePath, err)
	}
	return nil
}
