//go:build linux && !amd64 && !arm64

package sandbox

import "fmt"

func detectSeccomp() bool { return false }

func applySeccomp(_ Profile) error {
	return fmt.Errorf("%w: seccomp-bpf not implemented on this architecture", ErrUnsupported)
}
