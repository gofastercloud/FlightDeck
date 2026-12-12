// Package grant provides a thin, stable, zero-external-dependency public API
// for signing, verifying, and resolving host-signed WorktreeGrant manifests.
package grant

import (
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

const (
	// Version1 is the v1 WorktreeGrant schema version.
	Version1 = policy.WorktreeGrantVersion
	// Version2 is the v2 WorktreeGrant schema version (RFC 8707 / RFC 9396 / RFC 8693).
	Version2 = policy.WorktreeGrantVersion2
	// RelPath is the worktree-relative path to the signed grant manifest.
	RelPath = policy.WorktreeGrantRelPath

	RolePM      = policy.RolePM
	RoleCoS     = policy.RoleCoS
	RoleBuilder = policy.RoleBuilder
	RoleCritic  = policy.RoleCritic
	RoleCTO     = policy.RoleCTO

	NetworkPolicyNone      = policy.NetworkPolicyNone
	NetworkPolicyLoopback  = policy.NetworkPolicyLoopback
	NetworkPolicyAllowlist = policy.NetworkPolicyAllowlist

	SyscallProfileStrict  = policy.SyscallProfileStrict
	SyscallProfileBuilder = policy.SyscallProfileBuilder
	SyscallProfileNetwork = policy.SyscallProfileNetwork
)

// WorktreeGrant is a signed capability manifest binding an agent identity, role,
// task, file-ownership globs, and v2 runtime capabilities to a worktree root.
type WorktreeGrant = policy.WorktreeGrant

// ActorClaim represents an RFC 8693 nested delegation actor chain.
type ActorClaim = policy.ActorClaim

// RoleResolution is the outcome of resolving a caller's effective role and grant.
type RoleResolution = policy.RoleResolution

// NewActorChain constructs a nested RFC 8693 actor chain.
func NewActorChain(entries ...ActorClaim) *ActorClaim {
	return policy.NewActorChain(entries...)
}

// NormaliseV2Defaults sets Version=2 and sensible default network/syscall policies.
func NormaliseV2Defaults(g WorktreeGrant) WorktreeGrant {
	return policy.NormaliseGrantV2Defaults(g)
}

// ResolveKeyPath resolves the host-scoped HMAC signing key path.
func ResolveKeyPath(explicit, workdir string, getenv func(string) string) string {
	return policy.ResolveGrantKeyPath(explicit, workdir, getenv)
}

// LoadOrCreateKey loads the HMAC signing key from path or generates a new 32-byte key.
func LoadOrCreateKey(path string) ([]byte, error) {
	return policy.LoadOrCreateGrantKey(path)
}

// Sign validates and computes the HMAC-SHA256 signature for g.
func Sign(g WorktreeGrant, key []byte) (WorktreeGrant, error) {
	return policy.SignWorktreeGrant(g, key)
}

// Verify checks the schema, HMAC-SHA256 signature, expiry, and worktree containment.
func Verify(g WorktreeGrant, canonicalCwd string, key []byte, now time.Time) error {
	return policy.VerifyWorktreeGrant(g, canonicalCwd, key, now)
}

// Write signs and atomically writes <worktreeRoot>/.bsq/worktree-grant.json.
func Write(worktreeRoot string, g WorktreeGrant, key []byte) (string, error) {
	return policy.WriteWorktreeGrant(worktreeRoot, g, key)
}

// Find walks upward from startDir looking for .bsq/worktree-grant.json.
func Find(startDir string) (string, bool) {
	return policy.FindWorktreeGrant(startDir)
}

// ResolveEffectiveRole resolves the caller's role and verifies any worktree grant.
func ResolveEffectiveRole(cwd string, workspacePaths []string, getenv func(string) string, key []byte, now time.Time) RoleResolution {
	return policy.ResolveEffectiveRole(cwd, workspacePaths, getenv, key, now)
}
