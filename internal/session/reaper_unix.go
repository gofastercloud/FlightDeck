//go:build unix

package session

import (
	"context"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	reapPollInterval        = 50 * time.Millisecond
	portOwnerGrace          = 500 * time.Millisecond
	portOwnerPollInterval   = 25 * time.Millisecond
	portLookupTimeout       = 2 * time.Second
	procNetTCPListenState   = "0A"
	procNetTCPMinFieldCount = 10
)

// ReapOptions configures deterministic PGID orphan reaping, secondary loopback
// port-owner sweep, and scratch directory cleanup.
type ReapOptions struct {
	PGID           int
	ProtectedPGIDs []int
	BasePort       int
	Stride         int
	ScratchDir     string
	Grace          time.Duration
	Workdir        string
	Getenv         func(string) string
}

// ReapResult summarises the actions taken during ReapProcessGroup.
type ReapResult struct {
	PGID             int
	SkippedProtected bool
	TermSent         bool
	KillSent         bool
	Reaped           bool
	SweptPIDs        []int
	ScratchRemoved   bool
}

// ReapProcessGroup terminates an orphan process group safely:
//  1. Guards pgid > 1, pgid != os.Getpgrp(), and pgid not in ProtectedPGIDs.
//  2. Sends SIGTERM to -pgid, polls every 50ms up to Grace (default 2s), then SIGKILL.
//  3. Runs a mandatory secondary port-owner sweep on 127.0.0.1 across [BasePort, BasePort+Stride).
//  4. Removes ScratchDir if set.
func ReapProcessGroup(opts ReapOptions) (ReapResult, error) {
	res := ReapResult{PGID: opts.PGID}

	if opts.PGID <= 1 {
		return res, fmt.Errorf("refusing to reap invalid pgid %d", opts.PGID)
	}
	if opts.PGID == syscall.Getpgrp() || isProtectedPGID(opts.PGID, opts.ProtectedPGIDs) {
		res.SkippedProtected = true
		return res, fmt.Errorf("refusing to signal protected pgid %d", opts.PGID)
	}

	var explicitGrace *time.Duration
	if opts.Grace > 0 {
		g := opts.Grace
		explicitGrace = &g
	}
	grace := bsq.ResolveDurationConfig(explicitGrace, opts.Workdir, bsq.EnvReapGrace, bsq.DefaultReapGrace, false, opts.Getenv)

	if err := syscall.Kill(-opts.PGID, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			res.Reaped = true
		} else {
			return res, fmt.Errorf("sigterm pgid %d: %w", opts.PGID, err)
		}
	} else {
		res.TermSent = true
	}

	if res.TermSent {
		deadline := time.Now().Add(grace)
		for {
			_, _ = syscall.Wait4(-opts.PGID, nil, syscall.WNOHANG, nil)
			if errors.Is(syscall.Kill(-opts.PGID, 0), syscall.ESRCH) {
				res.Reaped = true
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(reapPollInterval)
		}

		if !res.Reaped {
			if err := syscall.Kill(-opts.PGID, syscall.SIGKILL); err != nil {
				if errors.Is(err, syscall.ESRCH) {
					res.Reaped = true
				} else {
					return res, fmt.Errorf("sigkill pgid %d: %w", opts.PGID, err)
				}
			} else {
				res.KillSent = true
				killDeadline := time.Now().Add(250 * time.Millisecond)
				for {
					_, _ = syscall.Wait4(-opts.PGID, nil, syscall.WNOHANG, nil)
					if errors.Is(syscall.Kill(-opts.PGID, 0), syscall.ESRCH) {
						res.Reaped = true
						break
					}
					if time.Now().After(killDeadline) {
						break
					}
					time.Sleep(portOwnerPollInterval)
				}
			}
		}
	}

	if opts.BasePort > 0 && opts.Stride > 0 {
		swept, sweepErr := sweepLoopbackPortOwners(opts.BasePort, opts.Stride, opts.ProtectedPGIDs)
		res.SweptPIDs = swept
		if sweepErr != nil {
			return res, sweepErr
		}
	}

	if scratch := strings.TrimSpace(opts.ScratchDir); scratch != "" {
		if err := os.RemoveAll(scratch); err != nil {
			return res, fmt.Errorf("remove scratch dir %q: %w", scratch, err)
		}
		res.ScratchRemoved = true
	}

	return res, nil
}

// ReapAndReleaseLease reaps the lease's process group, sweeps any lingering
// loopback port owners, removes the scratch directory, and releases the lease.
func ReapAndReleaseLease(leaseOpts PortLeaseOptions, lease PortLease, protectedPGIDs []int) (ReapResult, error) {
	scratchRoot := bsq.ResolveStringConfig(
		leaseOpts.ScratchRoot,
		lease.WorktreePath,
		bsq.EnvScratchRoot,
		bsq.DefaultScratchRoot(leaseOpts.Getenv),
		leaseOpts.Getenv,
	)
	scratchDir := ""
	if strings.TrimSpace(lease.Session) != "" {
		scratchDir = ScratchDirForLease(lease, scratchRoot)
	}

	res, reapErr := ReapProcessGroup(ReapOptions{
		PGID:           lease.PGID,
		ProtectedPGIDs: protectedPGIDs,
		BasePort:       lease.BasePort,
		Stride:         lease.Stride,
		ScratchDir:     scratchDir,
		Workdir:        lease.WorktreePath,
		Getenv:         leaseOpts.Getenv,
	})
	if res.SkippedProtected {
		return res, reapErr
	}

	relErr := ReleasePortLease(leaseOpts, lease.Slot)
	if reapErr != nil && relErr != nil {
		return res, fmt.Errorf("%v; release lease slot %d: %w", reapErr, lease.Slot, relErr)
	}
	if reapErr != nil {
		return res, reapErr
	}
	return res, relErr
}

func sweepLoopbackPortOwners(basePort, stride int, protectedPGIDs []int) ([]int, error) {
	seen := make(map[int]bool)
	var swept []int
	selfPID := os.Getpid()
	selfPGID := syscall.Getpgrp()

	for port := basePort; port < basePort+stride; port++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = ln.Close()
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), portLookupTimeout)
		pids, lookupErr := findLoopbackListenerPIDs(ctx, port)
		cancel()
		if lookupErr != nil {
			return swept, fmt.Errorf("lookup listener pid for port %d: %w", port, lookupErr)
		}

		for _, pid := range pids {
			if pid <= 1 || pid == selfPID || seen[pid] {
				continue
			}
			pgid, pgidErr := syscall.Getpgid(pid)
			if pgidErr == nil {
				if pgid == selfPGID || isProtectedPGID(pgid, protectedPGIDs) {
					continue
				}
			}
			seen[pid] = true
			if terminatePID(pid) {
				swept = append(swept, pid)
			}
		}
	}
	return swept, nil
}

func terminatePID(pid int) bool {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return errors.Is(err, syscall.ESRCH)
	}
	deadline := time.Now().Add(portOwnerGrace)
	for {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(portOwnerPollInterval)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		return errors.Is(err, syscall.ESRCH)
	}
	return true
}

// parseProcNetTCPListenInodes parses /proc/net/tcp (ipv6=false) or /proc/net/tcp6
// (ipv6=true) and returns socket inodes in LISTEN state (0A) bound to loopback or
// wildcard on the given port.
func parseProcNetTCPListenInodes(data []byte, port int, ipv6 bool) []string {
	var inodes []string
	seen := make(map[string]bool)

	for _, rawLine := range strings.Split(string(data), "\n") {
		fields := strings.Fields(rawLine)
		if len(fields) < procNetTCPMinFieldCount {
			continue
		}
		if !strings.EqualFold(fields[3], procNetTCPListenState) {
			continue
		}
		isLoopOrWildcard, parsedPort, ok := parseProcNetTCPAddr(fields[1], ipv6)
		if !ok || !isLoopOrWildcard || parsedPort != port {
			continue
		}
		inode := strings.TrimSpace(fields[9])
		if inode == "" || inode == "0" || seen[inode] {
			continue
		}
		seen[inode] = true
		inodes = append(inodes, inode)
	}
	return inodes
}

func parseProcNetTCPAddr(hexAddr string, ipv6 bool) (isLoopbackOrWildcard bool, port int, ok bool) {
	ipHex, portHex, found := strings.Cut(strings.TrimSpace(hexAddr), ":")
	if !found {
		return false, 0, false
	}
	parsedPort, err := strconv.ParseInt(portHex, 16, 32)
	if err != nil || parsedPort <= 0 || parsedPort > 65535 {
		return false, 0, false
	}
	ipUpper := strings.ToUpper(ipHex)
	if !ipv6 {
		if len(ipUpper) != 8 {
			return false, 0, false
		}
		// 127.0.0.1 in little-endian (0100007F), big-endian (7F000001), or 0.0.0.0.
		switch ipUpper {
		case "0100007F", "7F000001", "00000000":
			return true, int(parsedPort), true
		default:
			return false, int(parsedPort), true
		}
	}

	if len(ipUpper) != 32 {
		return false, 0, false
	}
	switch ipUpper {
	case "00000000000000000000000001000000", // ::1 (4x32-bit LE)
		"00000000000000000000000000000001", // ::1 (BE)
		"00000000000000000000000000000000", // ::
		"0000000000000000FFFF00000100007F", // ::ffff:127.0.0.1 (LE)
		"00000000000000000000FFFF7F000001": // ::ffff:127.0.0.1 (BE)
		return true, int(parsedPort), true
	default:
		return false, int(parsedPort), true
	}
}
