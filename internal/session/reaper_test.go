//go:build unix

package session

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// TestHelperListenerProcess is a subprocess helper used by
// TestReapSecondaryPortOwnerSweepAndRelease to hold a real 127.0.0.1 TCP socket.
func TestHelperListenerProcess(t *testing.T) {
	t.Parallel()
	portStr := os.Getenv("FLIGHTDECK_TEST_LISTENER_PORT")
	if portStr == "" {
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+portStr)
	if err != nil {
		os.Exit(2)
	}
	defer ln.Close()

	if readyFile := os.Getenv("FLIGHTDECK_TEST_READY_FILE"); readyFile != "" {
		_ = os.WriteFile(readyFile, []byte("ready\n"), 0600)
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}
}

func TestParseProcNetTCPListenInodes(t *testing.T) {
	t.Parallel()

	sampleV4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:4E20 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 12345 1 00000000 100 0 0 10 0
   1: 0100007F:4E20 00000000:0000 01 00000000:00000000 00:00000000 00000000  1000        0 99999 1 00000000 100 0 0 10 0
   2: 0200000A:4E20 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 55555 1 00000000 100 0 0 10 0
   3: 00000000:4E21 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 67890 1 00000000 100 0 0 10 0
`
	inodes4 := parseProcNetTCPListenInodes([]byte(sampleV4), 20000, false)
	if len(inodes4) != 1 || inodes4[0] != "12345" {
		t.Fatalf("parseProcNetTCPListenInodes(v4, 20000) = %v, want [12345]", inodes4)
	}
	inodesWildcard := parseProcNetTCPListenInodes([]byte(sampleV4), 20001, false)
	if len(inodesWildcard) != 1 || inodesWildcard[0] != "67890" {
		t.Fatalf("parseProcNetTCPListenInodes(v4, 20001) = %v, want [67890]", inodesWildcard)
	}

	sampleV6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:4E22 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 77777 1 00000000 100 0 0 10 0
`
	inodes6 := parseProcNetTCPListenInodes([]byte(sampleV6), 20002, true)
	if len(inodes6) != 1 || inodes6[0] != "77777" {
		t.Fatalf("parseProcNetTCPListenInodes(v6, 20002) = %v, want [77777]", inodes6)
	}
}

func TestReapProcessGroupProtectedPGID(t *testing.T) {
	t.Parallel()

	selfRes, err := ReapProcessGroup(ReapOptions{PGID: syscall.Getpgrp()})
	if err == nil || !selfRes.SkippedProtected {
		t.Fatalf("expected SkippedProtected error for self pgid, got res=%+v err=%v", selfRes, err)
	}

	protRes, err := ReapProcessGroup(ReapOptions{
		PGID:           999999,
		ProtectedPGIDs: []int{888888, 999999},
	})
	if err == nil || !protRes.SkippedProtected {
		t.Fatalf("expected SkippedProtected error for protected pgid, got res=%+v err=%v", protRes, err)
	}

	invRes, err := ReapProcessGroup(ReapOptions{PGID: 1})
	if err == nil || invRes.TermSent {
		t.Fatalf("expected invalid pgid error for pgid=1, got res=%+v err=%v", invRes, err)
	}
}

func TestReapProcessGroupSIGTERMAndSIGKILL(t *testing.T) {
	t.Parallel()

	// 1. Graceful SIGTERM reap.
	cmd := exec.Command("sh", "-c", "sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	res, err := ReapProcessGroup(ReapOptions{
		PGID:  pgid,
		Grace: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("ReapProcessGroup(SIGTERM) error = %v", err)
	}
	if !res.TermSent || !res.Reaped || res.KillSent {
		t.Fatalf("unexpected SIGTERM result: %+v", res)
	}
	_ = cmd.Wait()
	if killErr := syscall.Kill(-pgid, 0); !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("expected ESRCH after reap, got %v", killErr)
	}

	// 2. SIGTERM-ignoring child escalates to SIGKILL after Grace.
	stubborn := exec.Command("sh", "-c", "trap '' TERM; while true; do sleep 1; done")
	stubborn.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := stubborn.Start(); err != nil {
		t.Fatalf("start stubborn child: %v", err)
	}
	stubbornPGID := stubborn.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-stubbornPGID, syscall.SIGKILL)
		_ = stubborn.Wait()
	})

	// Give the shell a brief moment to install the SIGTERM trap.
	time.Sleep(100 * time.Millisecond)

	resKill, err := ReapProcessGroup(ReapOptions{
		PGID:  stubbornPGID,
		Grace: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ReapProcessGroup(SIGKILL) error = %v", err)
	}
	if !resKill.TermSent || !resKill.KillSent || !resKill.Reaped {
		t.Fatalf("unexpected SIGKILL result: %+v", resKill)
	}
	_ = stubborn.Wait()
	if killErr := syscall.Kill(-stubbornPGID, 0); !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("expected ESRCH after SIGKILL, got %v", killErr)
	}
}

func TestReapSecondaryPortOwnerSweepAndRelease(t *testing.T) {
	t.Parallel()

	// Find an ephemeral port and immediately release it for the helper process.
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen error = %v", err)
	}
	port := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	readyFile := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperListenerProcess$")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(),
		"FLIGHTDECK_TEST_LISTENER_PORT="+strconv.Itoa(port),
		"FLIGHTDECK_TEST_READY_FILE="+readyFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper listener: %v", err)
	}
	listenerPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-listenerPID, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for helper listener on port %d", port)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify the port is genuinely bound before reaping.
	if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		_ = ln.Close()
		t.Fatalf("expected port %d to be bound by helper pid %d", port, listenerPID)
	}

	// Acquire a lease with a dead/different PGID so ReapAndReleaseLease exercises
	// the mandatory secondary port-owner sweep to terminate listenerPID.
	deadCmd := exec.Command("true")
	deadCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := deadCmd.Run(); err != nil {
		t.Fatalf("run deadCmd: %v", err)
	}
	deadPGID := deadCmd.Process.Pid

	stateDir := filepath.Join(t.TempDir(), "state")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	wt := t.TempDir()
	leaseOpts := PortLeaseOptions{
		Session:      "sweep-test",
		WorktreePath: wt,
		PID:          deadPGID,
		PGID:         deadPGID,
		StateDir:     stateDir,
		ScratchRoot:  scratchRoot,
		RangeStart:   port,
		Stride:       1,
		MaxSlots:     1,
		PGIDAlive:    func(int) bool { return true },
		ProbePort:    func(int) error { return nil },
	}
	lease, err := AcquirePortLease(leaseOpts)
	if err != nil {
		t.Fatalf("AcquirePortLease error = %v", err)
	}

	scratchDir := ScratchDirForLease(lease, scratchRoot)
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("expected scratch dir %q to exist: %v", scratchDir, err)
	}

	res, err := ReapAndReleaseLease(leaseOpts, lease, nil)
	if err != nil {
		t.Fatalf("ReapAndReleaseLease error = %v", err)
	}
	_ = cmd.Wait()

	if !res.Reaped || !res.ScratchRemoved {
		t.Fatalf("expected Reaped && ScratchRemoved, got %+v", res)
	}
	foundSwept := false
	for _, pid := range res.SweptPIDs {
		if pid == listenerPID {
			foundSwept = true
			break
		}
	}
	if !foundSwept {
		t.Fatalf("expected SweptPIDs to contain listener PID %d, got %v", listenerPID, res.SweptPIDs)
	}

	// Port must now be free.
	lnAfter, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("expected port %d to be free after sweep, got %v", port, err)
	}
	_ = lnAfter.Close()

	// Scratch dir must be removed and lease released.
	if _, err := os.Stat(scratchDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected scratch dir %q to be removed, stat err = %v", scratchDir, err)
	}
	remaining, err := ListPortLeases(leaseOpts)
	if err != nil {
		t.Fatalf("ListPortLeases error = %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining leases, got %+v", remaining)
	}
}
