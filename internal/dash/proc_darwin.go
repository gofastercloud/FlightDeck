//go:build darwin

package dash

import (
	"context"
	"os/exec"
	"time"
)

const darwinPSTimeout = 2 * time.Second

// ListDescendants returns all transitive child processes of rootPID via
// `ps -eo pid=,ppid=,stat=,comm=` with a strict 2-second timeout.
func ListDescendants(rootPID int) ([]ProcessInfo, error) {
	if rootPID <= 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), darwinPSTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,stat=,comm=")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	all := parseDarwinPSOutput(string(out))
	return findDescendantsFromList(rootPID, all), nil
}
