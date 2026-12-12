// Package sandbox compiles signed WorktreeGrant capability manifests into
// OS-level execution sandboxes using pure Go stdlib (macOS Seatbelt and
// Linux Landlock LSM + seccomp-bpf) with zero external dependencies.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

// ErrUnsupported indicates that in-process sandboxing or the requested
// sandbox mechanism is not supported on the current host or kernel.
var ErrUnsupported = errors.New("sandbox: unsupported on current host")

// CompileOptions configures host-specific paths when compiling a grant
// into an OS-level sandbox Profile.
type CompileOptions struct {
	HomeDir       string
	ScratchDir    string
	GrantKeyPath  string
	ToolCacheDirs []string
	Getenv        func(string) string
}

// Profile is the platform-neutral compiled sandbox specification derived
// from a WorktreeGrant.
type Profile struct {
	WorktreeRoot        string
	ScratchDir          string
	ToolCacheDirs       []string
	DeniedReadPaths     []string
	DeniedReadGlobs     []string
	ProtectedWritePaths []string
	AllowedBinaries     []string
	NetworkPolicy       string
	EgressAllowlist     []string
	SyscallProfile      string
}

// HostCapabilities reports OS-level sandboxing support detected on the host.
type HostCapabilities struct {
	OS                string   `json:"os"`
	Arch              string   `json:"arch"`
	Backend           string   `json:"backend"`
	Available         bool     `json:"available"`
	SeatbeltAvailable bool     `json:"seatbelt_available,omitempty"`
	LandlockAvailable bool     `json:"landlock_available,omitempty"`
	LandlockABI       int      `json:"landlock_abi,omitempty"`
	SeccompAvailable  bool     `json:"seccomp_available,omitempty"`
	Detail            string   `json:"detail"`
	Warnings          []string `json:"warnings,omitempty"`
}

// DefaultProtectedWriteRelPaths returns the worktree-relative paths that must
// remain write-locked even inside an active builder worktree.
func DefaultProtectedWriteRelPaths() []string {
	return []string{
		".git/config",
		".git/hooks",
		".gemini",
		".claude",
		".bsq/worktree-grant.json",
		".github/workflows",
		".githooks",
		".agents",
	}
}

// CompileFromGrant compiles a v1 or v2 WorktreeGrant into a sandbox Profile.
func CompileFromGrant(grant policy.WorktreeGrant, opts CompileOptions) (Profile, error) {
	wt := strings.TrimSpace(grant.WorktreeRoot)
	if wt == "" {
		return Profile{}, errors.New("sandbox: grant worktree_root is required")
	}
	absWt, err := filepath.Abs(wt)
	if err != nil {
		return Profile{}, fmt.Errorf("sandbox: abs worktree_root: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(absWt); err == nil {
		absWt = resolved
	}
	absWt = filepath.Clean(absWt)

	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			home = resolved
		}
		home = filepath.Clean(home)
	}

	scratch := strings.TrimSpace(opts.ScratchDir)
	if scratch == "" {
		scratch = strings.TrimSpace(getenv("BSQ_SCRATCH_DIR"))
	}
	if scratch != "" {
		if resolved, err := filepath.EvalSymlinks(scratch); err == nil {
			scratch = resolved
		}
		scratch = filepath.Clean(scratch)
	}

	caches := append([]string(nil), opts.ToolCacheDirs...)
	if len(caches) == 0 {
		caches = defaultToolCacheDirs(getenv, home)
	}
	caches = dedupCleanPaths(caches)

	grantKey := strings.TrimSpace(opts.GrantKeyPath)
	if grantKey == "" {
		grantKey = policy.ResolveGrantKeyPath("", absWt, getenv)
	}

	deniedReads := defaultDeniedReadPaths(home, grantKey, getenv)
	protectedWrites := make([]string, 0, len(DefaultProtectedWriteRelPaths()))
	for _, rel := range DefaultProtectedWriteRelPaths() {
		protectedWrites = append(protectedWrites, filepath.Join(absWt, rel))
	}

	netPol := strings.TrimSpace(grant.NetworkPolicy)
	if netPol == "" {
		netPol = policy.NetworkPolicyLoopback
	}
	sysProf := strings.TrimSpace(grant.SyscallProfile)
	if sysProf == "" {
		sysProf = policy.SyscallProfileBuilder
	}

	return Profile{
		WorktreeRoot:        absWt,
		ScratchDir:          scratch,
		ToolCacheDirs:       caches,
		DeniedReadPaths:     deniedReads,
		DeniedReadGlobs:     []string{"*.pem", "*.key", ".env", ".env.*"},
		ProtectedWritePaths: protectedWrites,
		AllowedBinaries:     append([]string(nil), grant.AllowedBinaries...),
		NetworkPolicy:       netPol,
		EgressAllowlist:     append([]string(nil), grant.EgressAllowlist...),
		SyscallProfile:      sysProf,
	}, nil
}

// Capabilities probes the current host for OS-level sandboxing support.
func Capabilities() HostCapabilities {
	return hostCapabilities()
}

// Command returns an *exec.Cmd configured to run name with args inside the
// compiled OS-level sandbox Profile.
func Command(ctx context.Context, profile Profile, name string, args ...string) (*exec.Cmd, error) {
	return sandboxCommand(ctx, profile, name, args...)
}

// ApplyCurrentProcess applies the sandbox Profile directly to the calling
// OS process/thread (supported on Linux via Landlock + seccomp-bpf).
func ApplyCurrentProcess(profile Profile) error {
	return applyCurrentProcess(profile)
}

func defaultToolCacheDirs(getenv func(string) string, home string) []string {
	var dirs []string
	for _, envKey := range []string{"GOCACHE", "GOMODCACHE", "GOTMPDIR"} {
		if v := strings.TrimSpace(getenv(envKey)); v != "" {
			dirs = append(dirs, v)
		}
	}
	if runtime.GOOS == "darwin" && home != "" {
		dirs = append(dirs,
			filepath.Join(home, "Library", "Caches", "go-build"),
			filepath.Join(home, "go", "pkg", "mod"),
		)
	} else if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".cache", "go-build"),
			filepath.Join(home, "go", "pkg", "mod"),
		)
	}
	return dirs
}

func defaultDeniedReadPaths(home, grantKey string, getenv func(string) string) []string {
	var out []string
	if home != "" {
		out = append(out,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".aws"),
			filepath.Join(home, ".config", "gh", "hosts.yml"),
			filepath.Join(home, ".netrc"),
		)
	}
	if grantKey != "" {
		out = append(out, grantKey)
	}
	stateBase := strings.TrimSpace(getenv("XDG_STATE_HOME"))
	if stateBase == "" && home != "" {
		stateBase = filepath.Join(home, ".local", "state")
	}
	if stateBase != "" {
		out = append(out,
			filepath.Join(stateBase, "bsq", "grant.key"),
			filepath.Join(stateBase, "flightdeck", "grant.key"),
		)
	}
	return dedupCleanPaths(out)
}

func dedupCleanPaths(in []string) []string {
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		p = filepath.Clean(p)
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
