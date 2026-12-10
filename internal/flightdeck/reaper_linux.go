//go:build linux

package flightdeck

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func findLoopbackListenerPIDs(ctx context.Context, port int) ([]int, error) {
	inodes := make(map[string]bool)

	if data, err := os.ReadFile("/proc/net/tcp"); err == nil {
		for _, ino := range parseProcNetTCPListenInodes(data, port, false) {
			inodes["socket:["+ino+"]"] = true
		}
	}
	if data, err := os.ReadFile("/proc/net/tcp6"); err == nil {
		for _, ino := range parseProcNetTCPListenInodes(data, port, true) {
			inodes["socket:["+ino+"]"] = true
		}
	}
	if len(inodes) == 0 {
		return nil, nil
	}

	procEntries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}

	var pids []int
	seenPID := make(map[int]bool)
	for _, entry := range procEntries {
		if ctx.Err() != nil {
			return pids, ctx.Err()
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 {
			continue
		}
		fdDir := filepath.Join("/proc", entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			// Process may have exited or belong to another user; skip cleanly.
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if inodes[strings.TrimSpace(target)] && !seenPID[pid] {
				seenPID[pid] = true
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids, nil
}
