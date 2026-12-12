package policy

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// WorktreeGrantVersion is the current schema version for signed worktree grants.
	WorktreeGrantVersion = 1
	// WorktreeGrantRelPath is the worktree-relative path to the signed grant manifest.
	WorktreeGrantRelPath = ".bsq/worktree-grant.json"

	RolePM      = "pm"
	RoleCoS     = "cos"
	RoleBuilder = "builder"
	RoleCritic  = "critic"
	RoleCTO     = "cto"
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
	SpecDigest   string   `json:"spec_digest,omitempty"`
	WorktreeRoot string   `json:"worktree_root"` // canonical filepath.EvalSymlinks path
	AllowedGlobs []string `json:"allowed_globs"`
	DeniedGlobs  []string `json:"denied_globs"`
	IssuedAt     string   `json:"issued_at"`  // RFC3339UTC
	ExpiresAt    string   `json:"expires_at"` // RFC3339UTC
	Signature    string   `json:"signature"`  // hex(HMAC-SHA256(key, canonicalPayload))

	// v2 capability manifest claims (RFC 8707 / RFC 9396 / RFC 8693).
	Sub             string      `json:"sub,omitempty"`
	Act             *ActorClaim `json:"act,omitempty"`
	Aud             []string    `json:"aud,omitempty"`
	AllowedTools    []string    `json:"allowed_tools,omitempty"`
	AllowedMCPTools []string    `json:"allowed_mcp_tools,omitempty"`
	AllowedBinaries []string    `json:"allowed_binaries,omitempty"`
	NetworkPolicy   string      `json:"network_policy,omitempty"`
	EgressAllowlist []string    `json:"egress_allowlist,omitempty"`
	SyscallProfile  string      `json:"syscall_profile,omitempty"`
}

// RoleResolution is the outcome of resolving the caller's effective FlightDeck role.
type RoleResolution struct {
	Role       string         `json:"role"`
	Grant      *WorktreeGrant `json:"grant,omitempty"`
	GrantPath  string         `json:"grant_path,omitempty"`
	FailClosed bool           `json:"fail_closed,omitempty"`
	DenyReason string         `json:"deny_reason,omitempty"`
}

// ResolveGrantKeyPath resolves the host-scoped HMAC signing key path using unified config precedence.
func ResolveGrantKeyPath(explicit, workdir string, getenv func(string) string) string {
	return bsq.ResolveStringConfig(explicit, workdir, bsq.EnvGrantKeyPath, bsq.DefaultGrantKeyPath(getenv), getenv)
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create grant key dir %s: %w", filepath.Dir(path), err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate grant key: %w", err)
	}
	if err := bsq.WriteFileAtomic(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("install grant key %s: %w", path, err)
	}
	return key, nil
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
	if g.Version != WorktreeGrantVersion && g.Version != WorktreeGrantVersion2 {
		return time.Time{}, fmt.Errorf("unsupported grant version %d", g.Version)
	}
	if g.Version == WorktreeGrantVersion2 {
		if err := validateGrantV2Fields(g); err != nil {
			return time.Time{}, err
		}
	}
	if !slices.Contains([]string{RoleBuilder, RoleCritic, RoleCTO}, g.Role) {
		return time.Time{}, fmt.Errorf("invalid grant role %q", g.Role)
	}
	for _, req := range []struct{ name, val string }{
		{"run_id", g.RunID},
		{"session", g.Session},
		{"task_id", g.TaskID},
		{"agent_id", g.AgentID},
		{"worktree_root", g.WorktreeRoot},
	} {
		if strings.TrimSpace(req.val) == "" {
			return time.Time{}, fmt.Errorf("grant %s is required", req.name)
		}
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
	norm := normaliseGrantForSigning(g)
	sig, err := SignHMACJSON(key, norm)
	if err != nil {
		return WorktreeGrant{}, err
	}
	norm.Signature = sig
	return norm, nil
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
	if err := VerifyHMACJSON(key, normaliseGrantForSigning(g), g.Signature); err != nil {
		return err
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

// WriteWorktreeGrant signs and atomically writes <worktreeRoot>/.bsq/worktree-grant.json
// with 0444 permissions and registers .bsq/ in git info/exclude.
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
	targetPath := bsq.ResolveRepoStatePath(canonicalRoot, "worktree-grant.json")
	if err := bsq.WriteJSONAtomic(targetPath, signed, 0o444); err != nil {
		return "", fmt.Errorf("install worktree grant %s: %w", targetPath, err)
	}
	if err := bsq.EnsureGitInfoExcludeOptional(canonicalRoot, ".bsq/"); err != nil {
		return "", err
	}
	return targetPath, nil
}

// FindWorktreeGrant walks upward from canonicalised startDir, bounded by a .git
// entry or filesystem root, returning the first .bsq/worktree-grant.json found.
func FindWorktreeGrant(startDir string) (string, bool) {
	dir, err := canonicalisePathOrAncestor(startDir)
	if err != nil || dir == "" {
		return "", false
	}
	for {
		candidate := filepath.Join(dir, WorktreeGrantRelPath)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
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

// ResolveEffectiveRole resolves the caller's role following RFC-001 Section 3.2 precedence.
func ResolveEffectiveRole(cwd string, workspacePaths []string, getenv func(string) string, key []byte, now time.Time) RoleResolution {
	get := bsq.ResolveGetenv(getenv)
	rawCwd := strings.TrimSpace(cwd)
	if rawCwd == "" && len(workspacePaths) > 0 {
		rawCwd = strings.TrimSpace(workspacePaths[0])
	}
	if rawCwd == "" {
		rawCwd, _ = os.Getwd()
	}
	canonicalCwd, err := canonicalisePathOrAncestor(rawCwd)
	if err != nil {
		canonicalCwd = filepath.Clean(rawCwd)
	}

	if grantPath, ok := FindWorktreeGrant(canonicalCwd); ok {
		fail := func(reason string) RoleResolution {
			return RoleResolution{GrantPath: grantPath, FailClosed: true, DenyReason: reason}
		}
		data, err := os.ReadFile(grantPath)
		if err != nil {
			return fail(fmt.Sprintf("read worktree grant %s: %v", grantPath, err))
		}
		var grant WorktreeGrant
		if err := json.Unmarshal(data, &grant); err != nil {
			return fail(fmt.Sprintf("parse worktree grant %s: %v", grantPath, err))
		}
		if len(key) == 0 {
			return fail("worktree grant present but signing key is unavailable")
		}
		if err := VerifyWorktreeGrant(grant, canonicalCwd, key, now); err != nil {
			return fail(fmt.Sprintf("invalid worktree grant: %v", err))
		}
		return RoleResolution{Role: grant.Role, Grant: &grant, GrantPath: grantPath}
	}

	switch envRole := strings.ToLower(bsq.LookupEnv(get, "BSQ_ROLE")); envRole {
	case "":
		if req := strings.TrimSpace(bsq.LookupEnv(get, "BSQ_REQUIRE_BUILDER_GRANT")); req == "1" || strings.EqualFold(req, "true") {
			return RoleResolution{Role: RoleBuilder}
		}
		return RoleResolution{}
	case RolePM:
		return RoleResolution{Role: RolePM}
	case "orchestrator", RoleCoS:
		return RoleResolution{Role: RoleCoS}
	default:
		return RoleResolution{
			FailClosed: true,
			DenyReason: fmt.Sprintf("ungranted BSQ_ROLE=%q requires a signed worktree grant", envRole),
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
// not yet exist, by walking up to the nearest existing ancestor.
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
	for cur := abs; ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{resolved}, suffix...)...)), nil
		}
	}
}

func pathWithinRoot(target, root string) bool {
	t, r := filepath.Clean(target), filepath.Clean(root)
	if target == "" || root == "" || !filepath.IsAbs(t) || !filepath.IsAbs(r) {
		return false
	}
	rel, err := filepath.Rel(r, t)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}
