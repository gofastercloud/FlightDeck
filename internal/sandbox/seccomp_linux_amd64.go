//go:build linux && amd64

package sandbox

import "syscall"

const (
	auditArch      uint32 = 0xc000003e // AUDIT_ARCH_X86_64
	sysSocketNr    uint32 = syscall.SYS_SOCKET
	sysSetns       uint32 = 308
	sysFinitModule uint32 = 313
	sysBpf         uint32 = 321
	sysUserfaultfd uint32 = 323
)

func archDeniedSyscalls() []uint32 {
	return []uint32{
		syscall.SYS_PTRACE,
		syscall.SYS_KEXEC_LOAD,
		syscall.SYS_INIT_MODULE,
		sysFinitModule,
		syscall.SYS_DELETE_MODULE,
		syscall.SYS_REBOOT,
		syscall.SYS_SWAPON,
		syscall.SYS_SWAPOFF,
		syscall.SYS_MOUNT,
		syscall.SYS_UMOUNT2,
		syscall.SYS_PIVOT_ROOT,
		syscall.SYS_CHROOT,
		syscall.SYS_ACCT,
		syscall.SYS_SETTIMEOFDAY,
		syscall.SYS_CLOCK_SETTIME,
		syscall.SYS_ADJTIMEX,
		sysBpf,
		sysUserfaultfd,
		syscall.SYS_PERF_EVENT_OPEN,
		syscall.SYS_KEYCTL,
		syscall.SYS_ADD_KEY,
		syscall.SYS_REQUEST_KEY,
	}
}

func archStrictExtraDeniedSyscalls() []uint32 {
	return []uint32{
		syscall.SYS_UNSHARE,
		sysSetns,
	}
}
