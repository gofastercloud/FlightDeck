package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// EnvGrantKeyPath configures the path to the host-scoped HMAC worktree grant signing key.
	EnvGrantKeyPath = "BSQ_GRANT_KEY_PATH"
	// MaxCriticRubricBytes caps custom critic rubric files loaded into the prompt at 16 KB.
	MaxCriticRubricBytes = 16 * 1024

	rubricTruncatedSuffix = "\n\n[truncated: custom critic rubric exceeded 16 KB limit]"

	MergePolicyAuto          = "auto"
	MergePolicyCIGreen       = "ci-green"
	MergePolicyHumanApproval = "human-approval"
)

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

func stateRootDir(getenv func(string) string) string {
	get := resolveGetenv(getenv)
	if xdg := strings.TrimSpace(get("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq")
	}
	if home := strings.TrimSpace(get("HOME")); home != "" {
		return filepath.Join(home, ".local", "state", "bsq")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "bsq")
	}
	return filepath.Join(os.TempDir(), "bsq")
}

// ResolveStateFile resolves a host-scoped state path under $XDG_STATE_HOME/bsq/<elem>.
func ResolveStateFile(getenv func(string) string, elem ...string) string {
	return filepath.Join(append([]string{stateRootDir(getenv)}, elem...)...)
}

// ResolveRepoStatePath resolves a per-repo state path under <workdir>/.bsq/<elem>.
func ResolveRepoStatePath(workdir string, elem ...string) string {
	return filepath.Join(append([]string{filepath.Join(workdir, ".bsq")}, elem...)...)
}

// ResolveLedgerDir resolves the per-repo run-ledger directory (<workdir>/.bsq).
func ResolveLedgerDir(workdir string) string {
	return filepath.Join(workdir, ".bsq")
}

// DefaultGrantKeyPath returns the host-scoped path for the worktree grant HMAC signing key.
func DefaultGrantKeyPath(getenv func(string) string) string {
	return ResolveStateFile(getenv, "grant.key")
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
		if eqIdx <= 0 || strings.TrimSpace(line[:eqIdx]) != key {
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

// ResolveStringConfig resolves a string setting with precedence:
// explicit -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
func ResolveStringConfig(explicit, workdir, key, fallback string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if v := LookupEnv(getenv, key); v != "" {
		return v
	}
	if strings.TrimSpace(workdir) != "" {
		for _, filename := range []string{"bsq.env", ".bsq.env"} {
			if v := strings.TrimSpace(readEnvFileKey(filepath.Join(workdir, filename), key)); v != "" {
				return v
			}
		}
	}
	return fallback
}

func isCTOName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "cto" {
		return true
	}
	suffix, ok := strings.CutPrefix(lower, "cto-")
	if !ok || suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

// WriteFileAtomic writes data to path atomically via a temporary file in the
// same directory, applying perm and syncing before renaming into place.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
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

// WriteJSONAtomic marshals v as indented JSON with a trailing newline and
// writes it atomically to path with the given file permissions.
func WriteJSONAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON for %s: %w", path, err)
	}
	data = append(data, '\n')
	return WriteFileAtomic(path, data, perm)
}

// EnsureGitInfoExclude appends pattern to the repository's info/exclude file.
func EnsureGitInfoExclude(worktreeRoot, pattern string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil
	}
	cmd := exec.Command("git", "-C", worktreeRoot, "rev-parse", "--git-path", "info/exclude")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("resolve git info/exclude for %q: %w (%s)", worktreeRoot, err, strings.TrimSpace(stderr.String()))
	}
	excludePath := strings.TrimSpace(stdout.String())
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(worktreeRoot, excludePath)
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("create info/exclude dir for %q: %w", excludePath, err)
	}
	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %q: %w", excludePath, err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	f, err := os.OpenFile(excludePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open %q: %w", excludePath, err)
	}
	defer f.Close()
	prefix := ""
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		prefix = "\n"
	}
	if _, err := fmt.Fprintf(f, "%s%s\n", prefix, pattern); err != nil {
		return fmt.Errorf("append %q to %q: %w", pattern, excludePath, err)
	}
	return nil
}
