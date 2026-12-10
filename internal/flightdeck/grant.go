package flightdeck

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// WorktreeGrantVersion is the current schema version for signed worktree grants.
	WorktreeGrantVersion = 1

	// WorktreeGrantRelPath is the worktree-relative path to the signed grant manifest.
	WorktreeGrantRelPath = ".bsq/worktree-grant.json"
	LegacyWorktreeGrantRelPath = ".flightdeck/worktree-grant.json"

	// RolePM is the pure Project Manager role.
	RolePM = "pm"
	// RoleCoS is the Chief of Staff (orchestrator) role.
	RoleCoS = "cos"
	// RoleBuilder is the worktree-scoped builder role.
	RoleBuilder = "builder"
	// RoleCritic is the zero-context adversarial critic role.
	RoleCritic = "critic"
	// RoleCTO is the tech-lead / merge-authority role.
	RoleCTO = "cto"
)

// WorktreeGrant binds an agent identity, role, task, and file-ownership globs
// to a canonical worktree root via an HMAC-SHA256 signature.
type WorktreeGrant struct {
	Version      int      `json:"version"`
	RunID        string   `json:"run_id"`
	Session      string   `json:"session"`
	Role         string   `json:"role"` // "builder" | "critic" | "cto"
	TaskID       string   `json:"task_id"`
	AgentID      string   `json:"agent_id"`
	CriticID     string   `json:"critic_id,omitempty"`
	WorktreeRoot string   `json:"worktree_root"` // canonical filepath.EvalSymlinks path
	AllowedGlobs []string `json:"allowed_globs"`
	DeniedGlobs  []string `json:"denied_globs"`
	IssuedAt     string   `json:"issued_at"`  // RFC3339UTC
	ExpiresAt    string   `json:"expires_at"` // RFC3339UTC
	Signature    string   `json:"signature"`  // hex(HMAC-SHA256(key, canonicalPayload))
}

// RoleResolution is the outcome of resolving the caller's effective FlightDeck role.
type RoleResolution struct {
	Role       string         `json:"role"`
	Grant      *WorktreeGrant `json:"grant,omitempty"`
	GrantPath  string         `json:"grant_path,omitempty"`
	FailClosed bool           `json:"fail_closed,omitempty"`
	DenyReason string         `json:"deny_reason,omitempty"`
}

// ResolveGrantKeyPath resolves the host-scoped HMAC signing key path using
// unified config precedence: explicit -> FLIGHTDECK_GRANT_KEY_PATH -> .flightdeck.env -> DefaultGrantKeyPath.
func ResolveGrantKeyPath(explicit, workdir string, getenv func(string) string) string {
	return ResolveStringConfig(explicit, workdir, EnvGrantKeyPath, DefaultGrantKeyPath(getenv), getenv)
}

// LoadOrCreateGrantKey loads the HMAC signing key from path, or atomically generates
// a new 32-byte crypto/rand key with 0600 permissions (and 0700 parent directory) if missing.
func LoadOrCreateGrantKey(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("grant key path is empty")
	}

	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) == 0 {
			return nil, fmt.Errorf("grant key %s is empty", path)
		}
		return data, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read grant key %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create grant key dir %s: %w", dir, err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate grant key: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".grant.key.*")
	if err != nil {
		return nil, fmt.Errorf("create temp grant key: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("chmod temp grant key: %w", err)
	}
	if _, err := tmp.Write(key); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("write temp grant key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close temp grant key: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return nil, fmt.Errorf("install grant key %s: %w", path, err)
	}
	cleanup = false
	return key, nil
}

func isValidGrantRole(role string) bool {
	switch role {
	case RoleBuilder, RoleCritic, RoleCTO:
		return true
	default:
		return false
	}
}

func normaliseGrantForSigning(g WorktreeGrant) WorktreeGrant {
	if g.AllowedGlobs == nil {
		g.AllowedGlobs = []string{}
	}
	if g.DeniedGlobs == nil {
		g.DeniedGlobs = []string{}
	}
	g.Signature = ""
	return g
}

func canonicalGrantPayload(g WorktreeGrant) ([]byte, error) {
	return json.Marshal(normaliseGrantForSigning(g))
}

func validateGrantFields(g WorktreeGrant) (time.Time, error) {
	if g.Version != WorktreeGrantVersion {
		return time.Time{}, fmt.Errorf("unsupported grant version %d", g.Version)
	}
	if !isValidGrantRole(g.Role) {
		return time.Time{}, fmt.Errorf("invalid grant role %q", g.Role)
	}
	if strings.TrimSpace(g.RunID) == "" {
		return time.Time{}, errors.New("grant run_id is required")
	}
	if strings.TrimSpace(g.Session) == "" {
		return time.Time{}, errors.New("grant session is required")
	}
	if strings.TrimSpace(g.TaskID) == "" {
		return time.Time{}, errors.New("grant task_id is required")
	}
	if strings.TrimSpace(g.AgentID) == "" {
		return time.Time{}, errors.New("grant agent_id is required")
	}
	if strings.TrimSpace(g.WorktreeRoot) == "" {
		return time.Time{}, errors.New("grant worktree_root is required")
	}
	if _, err := time.Parse(time.RFC3339Nano, g.IssuedAt); err != nil {
		return time.Time{}, fmt.Errorf("invalid grant issued_at: %w", err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, g.ExpiresAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid grant expires_at: %w", err)
	}
	return expiresAt, nil
}

// SignWorktreeGrant validates required fields, normalises slices, and computes
// the HMAC-SHA256 signature over the canonical JSON payload.
func SignWorktreeGrant(g WorktreeGrant, key []byte) (WorktreeGrant, error) {
	if len(key) == 0 {
		return WorktreeGrant{}, errors.New("grant signing key is empty")
	}
	if g.Version == 0 {
		g.Version = WorktreeGrantVersion
	}
	if _, err := validateGrantFields(g); err != nil {
		return WorktreeGrant{}, err
	}
	if g.AllowedGlobs == nil {
		g.AllowedGlobs = []string{}
	}
	if g.DeniedGlobs == nil {
		g.DeniedGlobs = []string{}
	}

	payload, err := canonicalGrantPayload(g)
	if err != nil {
		return WorktreeGrant{}, fmt.Errorf("marshal canonical grant payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	g.Signature = hex.EncodeToString(mac.Sum(nil))
	return g, nil
}

// VerifyWorktreeGrant verifies the grant schema, HMAC-SHA256 signature, expiry,
// and that canonicalCwd lies within g.WorktreeRoot.
func VerifyWorktreeGrant(g WorktreeGrant, canonicalCwd string, key []byte, now time.Time) error {
	if len(key) == 0 {
		return errors.New("grant verification key is empty")
	}
	expiresAt, err := validateGrantFields(g)
	if err != nil {
		return err
	}
	if len(g.Signature) != 64 {
		return errors.New("invalid grant signature length")
	}
	gotSig, err := hex.DecodeString(g.Signature)
	if err != nil {
		return fmt.Errorf("invalid grant signature hex: %w", err)
	}

	payload, err := canonicalGrantPayload(g)
	if err != nil {
		return fmt.Errorf("marshal canonical grant payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return errors.New("grant signature mismatch")
	}

	if !now.Before(expiresAt) {
		return fmt.Errorf("grant expired at %s", g.ExpiresAt)
	}

	canonicalRoot, err := canonicaliseExistingPath(g.WorktreeRoot)
	if err != nil {
		canonicalRoot = filepath.Clean(g.WorktreeRoot)
	}
	if !pathWithinRoot(canonicalCwd, canonicalRoot) {
		return fmt.Errorf("cwd %q is outside worktree_root %q", canonicalCwd, canonicalRoot)
	}
	return nil
}

// WriteWorktreeGrant signs and atomically writes <worktreeRoot>/.flightdeck/worktree-grant.json
// with 0444 permissions (cleanly replacing any existing 0444 manifest) and registers
// .flightdeck/ in the repository's git info/exclude via `git rev-parse --git-path info/exclude`.
func WriteWorktreeGrant(worktreeRoot string, g WorktreeGrant, key []byte) (string, error) {
	canonicalRoot, err := canonicaliseExistingPath(worktreeRoot)
	if err != nil {
		return "", fmt.Errorf("canonicalise worktree root %q: %w", worktreeRoot, err)
	}
	g.WorktreeRoot = canonicalRoot

	signed, err := SignWorktreeGrant(g, key)
	if err != nil {
		return "", err
	}

	data, err := json.MarshalIndent(signed, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal worktree grant: %w", err)
	}
	data = append(data, '\n')

	targetPath := ResolveRepoStatePath(canonicalRoot, "worktree-grant.json")
	grantDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(grantDir, 0o755); err != nil {
		return "", fmt.Errorf("create grant dir %s: %w", grantDir, err)
	}

	tmp, err := os.CreateTemp(grantDir, ".worktree-grant.json.*")
	if err != nil {
		return "", fmt.Errorf("create temp worktree grant: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp worktree grant: %w", err)
	}
	if err := tmp.Chmod(0o444); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp worktree grant: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp worktree grant: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return "", fmt.Errorf("install worktree grant %s: %w", targetPath, err)
	}
	cleanup = false

	if err := EnsureGitInfoExclude(canonicalRoot, ".bsq/"); err != nil {
		return "", err
	}
	if err := EnsureGitInfoExclude(canonicalRoot, ".flightdeck/"); err != nil {
		return "", err
	}
	return targetPath, nil
}

// EnsureGitInfoExclude appends pattern to the repository's info/exclude file
// resolved via `git -C <worktreeRoot> rev-parse --git-path info/exclude`.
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
		return fmt.Errorf("git rev-parse --git-path info/exclude in %q: %w (%s)", worktreeRoot, err, strings.TrimSpace(stderr.String()))
	}

	excludePath := strings.TrimSpace(stdout.String())
	if excludePath == "" {
		return fmt.Errorf("git rev-parse --git-path info/exclude returned empty path for %q", worktreeRoot)
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(worktreeRoot, excludePath)
	}

	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("create git info dir for %s: %w", excludePath, err)
	}

	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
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

// FindWorktreeGrant walks upward from canonicalised startDir, bounded by a .git
// entry (file or directory) or the filesystem root, returning the first
// .flightdeck/worktree-grant.json found.
func FindWorktreeGrant(startDir string) (string, bool) {
	dir, err := canonicalisePathOrAncestor(startDir)
	if err != nil || dir == "" {
		return "", false
	}

	for {
		for _, rel := range []string{WorktreeGrantRelPath, LegacyWorktreeGrantRelPath} {
			candidate := filepath.Join(dir, rel)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, true
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// ResolveEffectiveRole resolves the caller's role following RFC-001 Section 3.2 precedence:
//  1. Canonicalise cwd (cwd -> workspacePaths[0] -> os.Getwd()).
//  2. Walk upward for .flightdeck/worktree-grant.json.
//  3. Valid grant -> grant.Role + *WorktreeGrant.
//  4. Invalid / tampered / expired / out-of-root grant -> FailClosed: true.
//  5. No grant + FLIGHTDECK_ROLE in {"pm","orchestrator","cos"} -> "pm" or "cos".
//  6. No grant + FLIGHTDECK_ROLE == "" -> non-FlightDeck session (Role: "", allow).
func ResolveEffectiveRole(cwd string, workspacePaths []string, getenv func(string) string, key []byte, now time.Time) RoleResolution {
	get := resolveGetenv(getenv)

	rawCwd := strings.TrimSpace(cwd)
	if rawCwd == "" && len(workspacePaths) > 0 {
		rawCwd = strings.TrimSpace(workspacePaths[0])
	}
	if rawCwd == "" {
		if wd, err := os.Getwd(); err == nil {
			rawCwd = wd
		}
	}

	canonicalCwd, err := canonicalisePathOrAncestor(rawCwd)
	if err != nil {
		canonicalCwd = filepath.Clean(rawCwd)
	}

	if grantPath, ok := FindWorktreeGrant(canonicalCwd); ok {
		data, err := os.ReadFile(grantPath)
		if err != nil {
			return RoleResolution{
				GrantPath:  grantPath,
				FailClosed: true,
				DenyReason: fmt.Sprintf("read worktree grant %s: %v", grantPath, err),
			}
		}
		var grant WorktreeGrant
		if err := json.Unmarshal(data, &grant); err != nil {
			return RoleResolution{
				GrantPath:  grantPath,
				FailClosed: true,
				DenyReason: fmt.Sprintf("parse worktree grant %s: %v", grantPath, err),
			}
		}
		if len(key) == 0 {
			return RoleResolution{
				GrantPath:  grantPath,
				FailClosed: true,
				DenyReason: "worktree grant present but signing key is unavailable",
			}
		}
		if err := VerifyWorktreeGrant(grant, canonicalCwd, key, now); err != nil {
			return RoleResolution{
				GrantPath:  grantPath,
				FailClosed: true,
				DenyReason: fmt.Sprintf("invalid worktree grant: %v", err),
			}
		}
		return RoleResolution{
			Role:      grant.Role,
			Grant:     &grant,
			GrantPath: grantPath,
		}
	}

	envRole := strings.ToLower(LookupEnvDual(get, "FLIGHTDECK_ROLE"))
	switch envRole {
	case "":
		return RoleResolution{Role: ""}
	case RolePM:
		return RoleResolution{Role: RolePM}
	case "orchestrator", RoleCoS:
		return RoleResolution{Role: RoleCoS}
	default:
		return RoleResolution{
			FailClosed: true,
			DenyReason: fmt.Sprintf("ungranted FLIGHTDECK_ROLE=%q requires a signed worktree grant", envRole),
		}
	}
}

func canonicaliseExistingPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("empty path")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// canonicalisePathOrAncestor resolves symlinks for p even when p itself does
// not yet exist, by walking up to the nearest existing ancestor and re-attaching
// the remaining relative suffix.
func canonicalisePathOrAncestor(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("empty path")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}

	var suffix []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(suffix))
			parts = append(parts, resolved)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func pathWithinRoot(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	t := filepath.Clean(target)
	r := filepath.Clean(root)
	if !filepath.IsAbs(t) || !filepath.IsAbs(r) {
		return false
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
