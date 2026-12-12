//go:build linux

package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

func hostCapabilities() HostCapabilities {
	abi := detectLandlockABI()
	seccomp := detectSeccomp()

	caps := HostCapabilities{
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		LandlockAvailable: abi > 0,
		LandlockABI:       abi,
		SeccompAvailable:  seccomp,
	}

	var parts []string
	if abi > 0 {
		parts = append(parts, fmt.Sprintf("landlock(abi=%d)", abi))
	} else {
		caps.Warnings = append(caps.Warnings, "Landlock LSM unavailable (requires Linux kernel >= 5.13)")
	}
	if seccomp {
		parts = append(parts, "seccomp-bpf")
	} else {
		caps.Warnings = append(caps.Warnings, "seccomp-bpf unavailable on this kernel/arch")
	}

	if len(parts) == 0 {
		caps.Backend = "none"
		caps.Available = false
		caps.Detail = "no Linux sandbox primitives available"
		return caps
	}
	caps.Backend = strings.Join(parts, "+")
	caps.Available = true
	caps.Detail = fmt.Sprintf("Linux %s", caps.Backend)
	return caps
}

func sandboxCommand(_ context.Context, _ Profile, _ string, _ ...string) (*exec.Cmd, error) {
	return nil, fmt.Errorf("%w: on Linux, call ApplyCurrentProcess(profile) inside the child process before exec", ErrUnsupported)
}

func applyCurrentProcess(p Profile) error {
	if err := applyLandlock(p); err != nil {
		return err
	}
	if err := applySeccomp(p); err != nil {
		return err
	}
	return nil
}
