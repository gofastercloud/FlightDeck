package gh

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// EnvGHAppID configures the GitHub App ID.
	EnvGHAppID = "BSQ_GH_APP_ID"
	// EnvGHAppInstallationID configures the GitHub App installation ID.
	EnvGHAppInstallationID = "BSQ_GH_APP_INSTALLATION_ID"
	// EnvGHAppPrivateKeyPath configures the host-scoped 0600 RSA private key PEM path.
	EnvGHAppPrivateKeyPath = "BSQ_GH_APP_PRIVATE_KEY_PATH"
	// EnvGHAppConfigDir configures the host-scoped GitHub App config directory (default ~/.config/bsq).
	EnvGHAppConfigDir = "BSQ_GH_APP_CONFIG_DIR"
	// EnvGHAppAPIBaseURL configures the GitHub REST API base URL (default https://api.github.com).
	EnvGHAppAPIBaseURL = "BSQ_GH_APP_API_BASE_URL"

	// DefaultMQMergeMethod is the default merge method used when none is specified.
	DefaultMQMergeMethod = "squash"
	// DefaultGHAPIBaseURL is the default GitHub REST API base URL.
	DefaultGHAPIBaseURL = "https://api.github.com"
)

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

// ResolveStateFile resolves a host-scoped state path under $XDG_STATE_HOME/bsq/<elem>
// (or ~/.local/state/bsq/<elem>).
func ResolveStateFile(getenv func(string) string, elem ...string) string {
	get := resolveGetenv(getenv)
	var root string
	if xdg := strings.TrimSpace(get("XDG_STATE_HOME")); xdg != "" {
		root = filepath.Join(xdg, "bsq")
	} else if home := strings.TrimSpace(get("HOME")); home != "" {
		root = filepath.Join(home, ".local", "state", "bsq")
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		root = filepath.Join(home, ".local", "state", "bsq")
	} else {
		root = filepath.Join(os.TempDir(), "bsq")
	}
	return filepath.Join(append([]string{root}, elem...)...)
}

// WriteJSONAtomic marshals v as indented JSON with a trailing newline and
// writes it atomically to path with the given file permissions.
func WriteJSONAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON for %s: %w", path, err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ResolveGitHubRepo resolves the GitHub (owner, repo) pair from `git remote get-url origin` in workdir.
func ResolveGitHubRepo(workdir string) (string, string, error) {
	args := []string{"remote", "get-url", "origin"}
	if wd := strings.TrimSpace(workdir); wd != "" {
		args = append([]string{"-C", wd}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", "", fmt.Errorf("git remote get-url origin: %s", msg)
	}
	return ParseGitHubRemoteURL(string(out))
}

// ParseGitHubRemoteURL extracts (owner, repo) from an HTTPS or SSH GitHub remote URL.
func ParseGitHubRemoteURL(rawURL string) (string, string, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", "", errors.New("empty git remote URL")
	}
	var pathPart string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", fmt.Errorf("parse git remote URL %q: %w", s, err)
		}
		pathPart = strings.TrimPrefix(u.Path, "/")
	} else if idx := strings.IndexByte(s, ':'); idx > 0 && !strings.Contains(s[:idx], "/") {
		pathPart = s[idx+1:]
	} else {
		return "", "", fmt.Errorf("unsupported git remote URL %q", s)
	}
	pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("cannot extract owner/repo from remote %q", s)
	}
	owner := strings.TrimSpace(parts[len(parts)-2])
	repo := strings.TrimSpace(parts[len(parts)-1])
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("invalid owner/repo in remote %q", s)
	}
	return owner, repo, nil
}
