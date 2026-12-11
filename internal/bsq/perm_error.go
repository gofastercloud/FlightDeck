package bsq

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// IsPermissionError reports whether err represents a local filesystem or
// socket permission failure (EPERM/EACCES), either as a Go/syscall error or
// inside a wrapped subprocess/Rex error message.
func IsPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "operation not permitted") ||
		strings.Contains(lower, "permission denied")
}
