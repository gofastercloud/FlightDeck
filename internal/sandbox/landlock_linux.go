//go:build linux

package sandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1 << 0

	landlockRulePathBeneath = 1
	landlockRuleNetPort     = 2

	landlockAccessFSExecute    = 1 << 0
	landlockAccessFSWriteFile  = 1 << 1
	landlockAccessFSReadFile   = 1 << 2
	landlockAccessFSReadDir    = 1 << 3
	landlockAccessFSRemoveDir  = 1 << 4
	landlockAccessFSRemoveFile = 1 << 5
	landlockAccessFSMakeChar   = 1 << 6
	landlockAccessFSMakeDir    = 1 << 7
	landlockAccessFSMakeReg    = 1 << 8
	landlockAccessFSMakeSock   = 1 << 9
	landlockAccessFSMakeFIFO   = 1 << 10
	landlockAccessFSMakeBlock  = 1 << 11
	landlockAccessFSMakeSym    = 1 << 12
	landlockAccessFSRefer      = 1 << 13 // ABI v2+
	landlockAccessFSTruncate   = 1 << 14 // ABI v3+

	landlockAccessNetBindTCP    = 1 << 0 // ABI v4+
	landlockAccessNetConnectTCP = 1 << 1 // ABI v4+

	prSetNoNewPrivs = 38
	oPath           = 0x200000 // O_PATH on Linux
)

// detectLandlockABI probes the kernel for Landlock LSM support and returns
// the supported ABI version (0 if unavailable).
func detectLandlockABI() int {
	r1, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 {
		return 0
	}
	return int(r1)
}

func landlockHandledFS(abi int) uint64 {
	mask := uint64(
		landlockAccessFSExecute |
			landlockAccessFSWriteFile |
			landlockAccessFSReadFile |
			landlockAccessFSReadDir |
			landlockAccessFSRemoveDir |
			landlockAccessFSRemoveFile |
			landlockAccessFSMakeChar |
			landlockAccessFSMakeDir |
			landlockAccessFSMakeReg |
			landlockAccessFSMakeSock |
			landlockAccessFSMakeFIFO |
			landlockAccessFSMakeBlock |
			landlockAccessFSMakeSym,
	)
	if abi >= 2 {
		mask |= landlockAccessFSRefer
	}
	if abi >= 3 {
		mask |= landlockAccessFSTruncate
	}
	return mask
}

func landlockReadOnlyFS(abi int) uint64 {
	return uint64(landlockAccessFSExecute|landlockAccessFSReadFile|landlockAccessFSReadDir) & landlockHandledFS(abi)
}

func landlockReadWriteFS(abi int) uint64 {
	return landlockHandledFS(abi)
}

func landlockHandledNet(abi int, networkPolicy string) uint64 {
	if abi < 4 {
		return 0
	}
	switch strings.TrimSpace(networkPolicy) {
	case policy.NetworkPolicyNone:
		return landlockAccessNetBindTCP | landlockAccessNetConnectTCP
	case policy.NetworkPolicyAllowlist:
		return landlockAccessNetConnectTCP
	default:
		// Landlock net_port filters by port number rather than IP address,
		// so loopback-only IP filtering cannot be expressed via net_port rules.
		return 0
	}
}

func applyLandlock(p Profile) error {
	abi := detectLandlockABI()
	if abi <= 0 {
		return fmt.Errorf("%w: kernel Landlock LSM unavailable", ErrUnsupported)
	}

	handledFS := landlockHandledFS(abi)
	handledNet := landlockHandledNet(abi, p.NetworkPolicy)

	// Build landlock_ruleset_attr: 8 bytes for ABI < 4, 16 bytes for ABI >= 4.
	var attrBuf [16]byte
	binary.LittleEndian.PutUint64(attrBuf[0:8], handledFS)
	attrSize := uintptr(8)
	if abi >= 4 && handledNet != 0 {
		binary.LittleEndian.PutUint64(attrBuf[8:16], handledNet)
		attrSize = 16
	}

	rulesetFD, _, errno := syscall.Syscall(
		sysLandlockCreateRuleset,
		uintptr(unsafe.Pointer(&attrBuf[0])),
		attrSize,
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	fd := int(rulesetFD)
	defer func() { _ = syscall.Close(fd) }()

	roMask := landlockReadOnlyFS(abi)
	rwMask := landlockReadWriteFS(abi)

	// Allow read-only access to standard system directories.
	for _, sysDir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/proc", "/sys", "/dev", "/opt", "/run"} {
		_ = addLandlockPathRule(fd, sysDir, roMask)
	}

	// Allow read-write access to WorktreeRoot, ScratchDir, and ToolCacheDirs.
	if err := addLandlockPathRule(fd, p.WorktreeRoot, rwMask); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("landlock worktree rule %q: %w", p.WorktreeRoot, err)
	}
	if p.ScratchDir != "" {
		_ = addLandlockPathRule(fd, p.ScratchDir, rwMask)
	}
	for _, cacheDir := range p.ToolCacheDirs {
		if cacheDir != "" {
			_ = addLandlockPathRule(fd, cacheDir, rwMask)
		}
	}

	// ABI v4+ TCP port restrictions.
	if abi >= 4 && handledNet != 0 {
		if strings.TrimSpace(p.NetworkPolicy) == policy.NetworkPolicyAllowlist {
			for _, ep := range p.EgressAllowlist {
				if port, ok := parsePortFromEndpoint(ep); ok {
					if err := addLandlockNetPortRule(fd, port, landlockAccessNetConnectTCP); err != nil {
						return fmt.Errorf("landlock net_port rule %d: %w", port, err)
					}
				}
			}
		}
	}

	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, uintptr(fd), 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

func addLandlockPathRule(rulesetFD int, path string, access uint64) error {
	pathFD, err := syscall.Open(path, oPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(pathFD) }()

	// struct landlock_path_beneath_attr is __attribute__((packed)): 8-byte access + 4-byte fd = 12 bytes.
	var attr [12]byte
	binary.LittleEndian.PutUint64(attr[0:8], access)
	binary.LittleEndian.PutUint32(attr[8:12], uint32(pathFD))

	_, _, errno := syscall.Syscall6(
		sysLandlockAddRule,
		uintptr(rulesetFD),
		landlockRulePathBeneath,
		uintptr(unsafe.Pointer(&attr[0])),
		0, 0, 0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}

func addLandlockNetPortRule(rulesetFD int, port uint16, access uint64) error {
	var attr [16]byte
	binary.LittleEndian.PutUint64(attr[0:8], access)
	binary.LittleEndian.PutUint64(attr[8:16], uint64(port))
	_, _, errno := syscall.Syscall6(
		sysLandlockAddRule,
		uintptr(rulesetFD),
		landlockRuleNetPort,
		uintptr(unsafe.Pointer(&attr[0])),
		0, 0, 0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}

func parsePortFromEndpoint(ep string) (uint16, bool) {
	ep = strings.TrimSpace(ep)
	if ep == "" {
		return 0, false
	}
	_, portStr, err := net.SplitHostPort(ep)
	if err != nil {
		return 0, false
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || p == 0 {
		return 0, false
	}
	return uint16(p), true
}
