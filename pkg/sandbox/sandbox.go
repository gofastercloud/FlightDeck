// Package sandbox provides a thin, stable, zero-external-dependency public API
// for compiling WorktreeGrant manifests into OS-level execution sandboxes
// (macOS Seatbelt and Linux Landlock LSM + seccomp-bpf).
package sandbox

import (
	"context"
	"os/exec"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/sandbox"
)

// ErrUnsupported indicates that the requested sandbox mechanism is not
// supported on the current host or kernel.
var ErrUnsupported = sandbox.ErrUnsupported

// CompileOptions configures host-specific paths when compiling a grant.
type CompileOptions = sandbox.CompileOptions

// Profile is the platform-neutral compiled sandbox specification.
type Profile = sandbox.Profile

// HostCapabilities reports OS-level sandboxing support detected on the host.
type HostCapabilities = sandbox.HostCapabilities

// CompileFromGrant compiles a v1 or v2 WorktreeGrant into a sandbox Profile.
func CompileFromGrant(g policy.WorktreeGrant, opts CompileOptions) (Profile, error) {
	return sandbox.CompileFromGrant(g, opts)
}

// Capabilities probes the current host for OS-level sandboxing support.
func Capabilities() HostCapabilities {
	return sandbox.Capabilities()
}

// Command returns an *exec.Cmd configured to run name inside profile.
func Command(ctx context.Context, profile Profile, name string, args ...string) (*exec.Cmd, error) {
	return sandbox.Command(ctx, profile, name, args...)
}

// ApplyCurrentProcess applies profile directly to the calling OS process/thread.
func ApplyCurrentProcess(profile Profile) error {
	return sandbox.ApplyCurrentProcess(profile)
}
