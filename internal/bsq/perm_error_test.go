package bsq

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"
)

func TestIsPermissionError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "os.ErrPermission", err: os.ErrPermission, want: true},
		{name: "fs.ErrPermission", err: fs.ErrPermission, want: true},
		{name: "syscall.EPERM", err: syscall.EPERM, want: true},
		{name: "syscall.EACCES", err: syscall.EACCES, want: true},
		{name: "wrapped EPERM", err: fmt.Errorf("dial local rex socket: %w", syscall.EPERM), want: true},
		{name: "wrapped EACCES", err: fmt.Errorf("open state file: %w", syscall.EACCES), want: true},
		{name: "subprocess operation not permitted", err: errors.New("rex: dial unix /tmp/rex.sock: Operation not permitted"), want: true},
		{name: "subprocess permission denied", err: errors.New("rex: Permission Denied"), want: true},
		{name: "os.ErrNotExist", err: os.ErrNotExist, want: false},
		{name: "syscall.ENOENT", err: syscall.ENOENT, want: false},
		{name: "connection refused", err: errors.New("dial unix /tmp/rex.sock: connection refused"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPermissionError(tc.err); got != tc.want {
				t.Fatalf("IsPermissionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
