//go:build linux

package dash

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ListDescendants returns all transitive child processes of rootPID by scanning
// /proc/<pid>/stat and /proc/<pid>/cmdline using pure stdlib (zero subprocesses).
func ListDescendants(rootPID int) ([]ProcessInfo, error) {
	if rootPID <= 0 {
		return nil, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}

	all := make([]ProcessInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statBytes, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		info, err := parseLinuxProcStat(string(statBytes))
		if err != nil {
			continue
		}
		if cmdBytes, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline")); err == nil && len(cmdBytes) > 0 {
			cleaned := bytes.ReplaceAll(cmdBytes, []byte{0}, []byte{' '})
			info.Cmdline = strings.TrimSpace(string(cleaned))
		}
		all = append(all, info)
	}
	return findDescendantsFromList(rootPID, all), nil
}
