//go:build unix

package fleet

import (
	"os"
	"syscall"
)

func lockFleetWakeFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func unlockFleetWakeFile(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
