//go:build linux && (amd64 || arm64)

package sandbox

import (
	"fmt"
	"syscall"
	"unsafe"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

const (
	prGetSeccomp      = 21
	prSetSeccomp      = 22
	seccompModeFilter = 2

	bpfLD  = 0x00
	bpfW   = 0x00
	bpfABS = 0x20
	bpfJMP = 0x05
	bpfJEQ = 0x10
	bpfK   = 0x00
	bpfRET = 0x06

	seccompRetKillProcess = 0x80000000
	seccompRetErrno       = 0x00050000
	seccompRetAllow       = 0x7fff0000

	seccompDataOffsetNr   = 0
	seccompDataOffsetArch = 4
	seccompDataOffsetArg0 = 16
)

type sockFilter struct {
	Code uint16
	JT   uint8
	JF   uint8
	K    uint32
}

type sockFprog struct {
	Len    uint16
	Pad    [6]byte
	Filter *sockFilter
}

func bpfStmt(code uint16, k uint32) sockFilter {
	return sockFilter{Code: code, K: k}
}

func bpfJump(code uint16, k uint32, jt, jf uint8) sockFilter {
	return sockFilter{Code: code, JT: jt, JF: jf, K: k}
}

func detectSeccomp() bool {
	r1, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prGetSeccomp, 0, 0, 0, 0, 0)
	return errno == 0 && int(r1) >= 0
}

func applySeccomp(p Profile) error {
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}

	denied := append([]uint32(nil), archDeniedSyscalls()...)
	if p.SyscallProfile == policy.SyscallProfileStrict {
		denied = append(denied, archStrictExtraDeniedSyscalls()...)
	}

	var insns []sockFilter
	// 1. Verify architecture matches native audit arch.
	insns = append(insns,
		bpfStmt(bpfLD|bpfW|bpfABS, seccompDataOffsetArch),
		bpfJump(bpfJMP|bpfJEQ|bpfK, auditArch, 1, 0),
		bpfStmt(bpfRET|bpfK, seccompRetKillProcess),
	)

	// 2. Load syscall number.
	insns = append(insns, bpfStmt(bpfLD|bpfW|bpfABS, seccompDataOffsetNr))

	denyRet := uint32(seccompRetErrno | uint32(syscall.EPERM))
	for _, nr := range denied {
		insns = append(insns,
			bpfJump(bpfJMP|bpfJEQ|bpfK, nr, 0, 1),
			bpfStmt(bpfRET|bpfK, denyRet),
		)
	}

	// 3. When network_policy == "none", block AF_INET (2) and AF_INET6 (10) in socket(2).
	if p.NetworkPolicy == policy.NetworkPolicyNone {
		insns = append(insns,
			bpfJump(bpfJMP|bpfJEQ|bpfK, sysSocketNr, 0, 5),
			bpfStmt(bpfLD|bpfW|bpfABS, seccompDataOffsetArg0),
			bpfJump(bpfJMP|bpfJEQ|bpfK, syscall.AF_INET, 2, 0),
			bpfJump(bpfJMP|bpfJEQ|bpfK, syscall.AF_INET6, 1, 0),
			bpfStmt(bpfRET|bpfK, seccompRetAllow),
			bpfStmt(bpfRET|bpfK, denyRet),
		)
	}

	// 4. Default allow.
	insns = append(insns, bpfStmt(bpfRET|bpfK, seccompRetAllow))

	prog := sockFprog{
		Len:    uint16(len(insns)),
		Filter: &insns[0],
	}
	if _, _, errno := syscall.Syscall6(
		syscall.SYS_PRCTL,
		prSetSeccomp,
		seccompModeFilter,
		uintptr(unsafe.Pointer(&prog)),
		0, 0, 0,
	); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_SECCOMP): %w", errno)
	}
	return nil
}
