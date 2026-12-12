//go:build !darwin && !linux

package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
)

func hostCapabilities() HostCapabilities {
	return HostCapabilities{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Backend:   "none",
		Available: false,
		Detail:    fmt.Sprintf("OS-level sandbox unsupported on %s/%s", runtime.GOOS, runtime.GOARCH),
		Warnings:  []string{"no OS sandbox backend on " + runtime.GOOS},
	}
}

func sandboxCommand(_ context.Context, _ Profile, _ string, _ ...string) (*exec.Cmd, error) {
	return nil, ErrUnsupported
}

func applyCurrentProcess(_ Profile) error {
	return ErrUnsupported
}
