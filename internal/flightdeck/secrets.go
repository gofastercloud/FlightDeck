package flightdeck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

const maxSecretEnvBytes = 1 << 20 // 1 MiB

// SecretBundle holds environment secrets loaded from an ephemeral 0600 file.
// Secret values are stored as mutable byte slices so Scrub/Close can zero them
// in memory once injected into a child process environment.
type SecretBundle struct {
	mu       sync.RWMutex
	entries  map[string][]byte
	scrubbed bool
}

// Len returns the number of secret keys currently held in the bundle.
func (b *SecretBundle) Len() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.entries)
}

// Keys returns the sorted list of secret key names without exposing values.
func (b *SecretBundle) Keys() []string {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	keys := make([]string, 0, len(b.entries))
	for k := range b.entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ApplyToEnv returns a new environment slice suitable for exec.Cmd.Env by
// merging/overriding the bundle's secrets onto a copy of baseEnv at execve time.
func (b *SecretBundle) ApplyToEnv(baseEnv []string) []string {
	out := make([]string, 0, len(baseEnv)+b.Len())
	if b == nil {
		return append(out, baseEnv...)
	}

	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.scrubbed || len(b.entries) == 0 {
		return append(out, baseEnv...)
	}

	seen := make(map[string]bool, len(b.entries))
	for _, entry := range baseEnv {
		if k, _, ok := strings.Cut(entry, "="); ok {
			if val, exists := b.entries[k]; exists {
				if !seen[k] {
					out = append(out, k+"="+string(val))
					seen[k] = true
				}
				continue
			}
		}
		out = append(out, entry)
	}

	keys := make([]string, 0, len(b.entries))
	for k := range b.entries {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = append(out, k+"="+string(b.entries[k]))
	}
	return out
}

// Scrub zeroes all secret byte buffers in memory and clears the bundle.
func (b *SecretBundle) Scrub() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, buf := range b.entries {
		clear(buf)
		delete(b.entries, k)
	}
	b.scrubbed = true
}

// Close implements io.Closer by scrubbing all secret material from memory.
func (b *SecretBundle) Close() error {
	b.Scrub()
	return nil
}

// String implements fmt.Stringer without leaking secret values.
func (b *SecretBundle) String() string {
	if b == nil {
		return "SecretBundle<nil>"
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.scrubbed {
		return "SecretBundle{scrubbed:true}"
	}
	keys := make([]string, 0, len(b.entries))
	for k := range b.entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"=[REDACTED]")
	}
	return "SecretBundle{" + strings.Join(parts, ", ") + "}"
}

// GoString implements fmt.GoStringer without leaking secret values.
func (b *SecretBundle) GoString() string {
	return b.String()
}

// MarshalJSON implements json.Marshaler with all secret values redacted.
func (b *SecretBundle) MarshalJSON() ([]byte, error) {
	if b == nil {
		return []byte("null"), nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	redacted := make(map[string]string, len(b.entries))
	for k := range b.entries {
		redacted[k] = "[REDACTED]"
	}
	return json.Marshal(redacted)
}

// SecretEnvPath resolves the default tmpfs secret-mount path for session:
// $XDG_RUNTIME_DIR/bsq/secrets/<session>.env, falling back to
// $XDG_RUNTIME_DIR/flightdeck/secrets/<session>.env if the bsq file does not
// exist and the legacy flightdeck file does.
func SecretEnvPath(session string, getenv func(string) string) (string, error) {
	cleanSession, err := sanitiseSecretSessionName(session)
	if err != nil {
		return "", err
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	runtimeDir := strings.TrimSpace(getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return "", errors.New("XDG_RUNTIME_DIR is not set")
	}
	bsqPath := filepath.Join(runtimeDir, "bsq", "secrets", cleanSession+".env")
	if _, err := os.Lstat(bsqPath); err == nil {
		return bsqPath, nil
	} else if !os.IsNotExist(err) {
		return bsqPath, nil
	}

	legacyPath := filepath.Join(runtimeDir, "flightdeck", "secrets", cleanSession+".env")
	if _, err := os.Lstat(legacyPath); err == nil {
		return legacyPath, nil
	}
	return bsqPath, nil
}

// LoadSessionSecrets loads secrets from explicitPath when non-empty, or from
// SecretEnvPath(session, getenv) otherwise.
func LoadSessionSecrets(session, explicitPath string, getenv func(string) string) (*SecretBundle, error) {
	target := strings.TrimSpace(explicitPath)
	if target == "" {
		resolved, err := SecretEnvPath(session, getenv)
		if err != nil {
			return nil, err
		}
		target = resolved
	}
	return LoadSecretEnv(target)
}

// LoadSecretEnv reads and parses a 0600 regular secret env file into a
// SecretBundle, rejecting symlinks, non-regular files, and overly permissive modes.
func LoadSecretEnv(path string) (*SecretBundle, error) {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return nil, errors.New("secret env path must not be empty")
	}

	linfo, err := os.Lstat(cleanPath)
	if err != nil {
		return nil, fmt.Errorf("stat secret env %q: %w", cleanPath, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("secret env %q must not be a symlink", cleanPath)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("secret env %q must be a regular file", cleanPath)
	}

	f, err := os.OpenFile(cleanPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open secret env %q: %w", cleanPath, err)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("fstat secret env %q: %w", cleanPath, err)
	}
	if !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("secret env %q must be a regular file", cleanPath)
	}
	if !os.SameFile(linfo, finfo) {
		return nil, fmt.Errorf("secret env %q changed during open", cleanPath)
	}
	if perm := finfo.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("secret env %q has insecure permissions %04o (must not grant group/other access)", cleanPath, perm)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxSecretEnvBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read secret env %q: %w", cleanPath, err)
	}
	defer clear(data)
	if len(data) > maxSecretEnvBytes {
		return nil, fmt.Errorf("secret env %q exceeds %d bytes", cleanPath, maxSecretEnvBytes)
	}

	entries, err := parseSecretEnvLines(data)
	if err != nil {
		return nil, fmt.Errorf("parse secret env %q: %w", cleanPath, err)
	}
	return &SecretBundle{entries: entries}, nil
}

func sanitiseSecretSessionName(session string) (string, error) {
	trimmed := strings.TrimSpace(session)
	if trimmed == "" {
		return "", errors.New("secret session name must not be empty")
	}
	if trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("invalid secret session name %q: path traversal not allowed", session)
	}
	if strings.ContainsAny(trimmed, "/\\") {
		return "", fmt.Errorf("invalid secret session name %q: path separators not allowed", session)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "", fmt.Errorf("invalid secret session name %q: control characters not allowed", session)
		}
	}
	return trimmed, nil
}

func parseSecretEnvLines(data []byte) (map[string][]byte, error) {
	entries := make(map[string][]byte)
	lines := bytes.Split(data, []byte{'\n'})
	for idx, rawLine := range lines {
		lineNum := idx + 1
		line := strings.TrimSpace(strings.TrimSuffix(string(rawLine), "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
		}

		rawKey, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", lineNum)
		}
		key := strings.TrimSpace(rawKey)
		if !isValidEnvVarName(key) {
			return nil, fmt.Errorf("line %d: invalid environment variable name %q", lineNum, key)
		}

		val, err := parseSecretEnvValue(rawVal)
		if err != nil {
			return nil, fmt.Errorf("line %d (%s): %w", lineNum, key, err)
		}
		if prev, exists := entries[key]; exists {
			clear(prev)
		}
		entries[key] = val
	}
	return entries, nil
}

func isValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func parseSecretEnvValue(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte{}, nil
	}
	quote := trimmed[0]
	if quote == '\'' || quote == '"' {
		if len(trimmed) < 2 || trimmed[len(trimmed)-1] != quote {
			return nil, errors.New("unterminated quoted value")
		}
		inner := trimmed[1 : len(trimmed)-1]
		if quote == '\'' {
			return []byte(inner), nil
		}
		return unescapeDoubleQuotedSecret(inner), nil
	}
	return []byte(trimmed), nil
}

func unescapeDoubleQuotedSecret(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				out = append(out, '\n')
				i++
				continue
			case 'r':
				out = append(out, '\r')
				i++
				continue
			case 't':
				out = append(out, '\t')
				i++
				continue
			case '"', '\\':
				out = append(out, s[i+1])
				i++
				continue
			}
		}
		out = append(out, s[i])
	}
	return out
}
