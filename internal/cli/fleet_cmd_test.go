package cli

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"strings"
	"syscall"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/hook"
)

func TestRunFleetCmd_StatusPermissionError(t *testing.T) {
	permErr := fmt.Errorf("dial unix /tmp/rex.sock: %w", syscall.EPERM)
	runner := &cliFakeFleetRunner{
		localSessionErr: permErr,
	}
	deps := fleetCmdDeps{
		discover: func(opts fleet.FleetOptions) fleet.FleetReport {
			opts.Runner = runner
			opts.StateDir = t.TempDir()
			opts.BrainDir = t.TempDir()
			opts.ClaudeDir = t.TempDir()
			return fleet.DiscoverFleet(opts)
		},
		getenv: func(string) string { return "" },
	}

	for _, args := range [][]string{
		{"status", "--local-only"},
		{"status", "--local-only", "--json"},
	} {
		var stdout, stderr bytes.Buffer
		code := runFleetCmdWithDeps(args, nil, &stdout, &stderr, deps)
		if code != 1 {
			t.Fatalf("args=%v: exit code = %d, want 1 (stderr=%q)", args, code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("args=%v: expected empty stdout on permission error, got %q", args, stdout.String())
		}
		if !strings.Contains(stderr.String(), "operation not permitted") {
			t.Fatalf("args=%v: stderr = %q, want 'operation not permitted'", args, stderr.String())
		}
	}
}

func TestRunFleetCmd_StatusRemoteOfflineExitsZero(t *testing.T) {
	runner := &cliFakeFleetRunner{
		hosts: []string{"hobby-pi"},
		remoteSessionErr: map[string]error{
			"hobby-pi": errors.New("ssh: connect to host hobby-pi: connection refused"),
		},
	}
	deps := fleetCmdDeps{
		discover: func(opts fleet.FleetOptions) fleet.FleetReport {
			opts.Runner = runner
			opts.StateDir = t.TempDir()
			opts.BrainDir = t.TempDir()
			opts.ClaudeDir = t.TempDir()
			return fleet.DiscoverFleet(opts)
		},
		getenv: func(string) string { return "" },
	}

	var stdout, stderr bytes.Buffer
	code := runFleetCmdWithDeps([]string{"status"}, nil, &stdout, &stderr, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "hobby-pi") {
		t.Fatalf("stdout = %q, want unreachable remote host hobby-pi", stdout.String())
	}
}

func TestRunFleetCmd_ReadPermissionErrorVsEmpty(t *testing.T) {
	var stdout, stderr bytes.Buffer
	permDeps := fleetCmdDeps{
		readMessages: func(string, int64, string) ([]bsq.FleetBoardMessage, error) {
			return nil, fmt.Errorf("open fleet board: %w", syscall.EACCES)
		},
		readUnread: func(string, string, bool) ([]bsq.FleetBoardMessage, error) {
			return nil, fmt.Errorf("read fleet board cursor: %w", syscall.EPERM)
		},
		getenv: func(k string) string {
			if k == "BSQ_SESSION" {
				return "BS-core"
			}
			return ""
		},
	}

	code := runFleetCmdWithDeps([]string{"read", "--project", "demo"}, nil, &stdout, &stderr, permDeps)
	if code != 1 {
		t.Fatalf("fleet read EACCES: code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "permission denied") {
		t.Fatalf("fleet read EACCES: stderr = %q, want 'permission denied'", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runFleetCmdWithDeps([]string{"read", "--project", "demo", "--unread"}, nil, &stdout, &stderr, permDeps)
	if code != 1 {
		t.Fatalf("fleet read --unread EPERM: code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "operation not permitted") {
		t.Fatalf("fleet read --unread EPERM: stderr = %q, want 'operation not permitted'", stderr.String())
	}

	// Empty board (ENOENT) exits 0 and renders empty board notice.
	stdout.Reset()
	stderr.Reset()
	emptyDeps := fleetCmdDeps{
		readMessages: func(string, int64, string) ([]bsq.FleetBoardMessage, error) {
			return nil, nil
		},
		getenv: func(string) string { return "" },
	}
	code = runFleetCmdWithDeps([]string{"read", "--project", "demo"}, nil, &stdout, &stderr, emptyDeps)
	if code != 0 {
		t.Fatalf("fleet read ENOENT: code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "no messages on board yet") {
		t.Fatalf("fleet read ENOENT: stdout = %q, want empty board message", stdout.String())
	}
}

func TestRunFleetCmd_BoardAndSendPermissionError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	deps := fleetCmdDeps{
		runBoard: func(fleet.FleetBoardOptions) error {
			return fmt.Errorf("open fleet board: %w", syscall.EPERM)
		},
		fleetSend: func(fleet.FleetSendOptions) error {
			return fmt.Errorf("dial local rex socket: %w", syscall.EPERM)
		},
		getenv: func(string) string { return "" },
	}

	code := runFleetCmdWithDeps([]string{"board", "--project", "demo"}, nil, &stdout, &stderr, deps)
	if code != 1 {
		t.Fatalf("fleet board EPERM: code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "operation not permitted") {
		t.Fatalf("fleet board EPERM: stderr = %q, want 'operation not permitted'", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runFleetCmdWithDeps([]string{"send", "--project", "demo", "BS-PM-demo", "hello"}, nil, &stdout, &stderr, deps)
	if code != 1 {
		t.Fatalf("fleet send EPERM: code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "operation not permitted") {
		t.Fatalf("fleet send EPERM: stderr = %q, want 'operation not permitted'", stderr.String())
	}
}

func TestRunFleetCmd_UnreadMarkReadAfterHookDelivery(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	t.Setenv("BSQ_PROJECT", "demo")
	t.Setenv("BSQ_SESSION", "BS-PM-demo")
	t.Setenv("BSQ_ROLE", "pm")

	if _, err := bsq.AppendFleetMessage("demo", "BS-core", "BS-PM-demo", "[done] PR #7 merged"); err != nil {
		t.Fatalf("AppendFleetMessage: %v", err)
	}

	var hookOut bytes.Buffer
	hook.RunHook("working", strings.NewReader(`{}`), &hookOut, "", func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_PROJECT":
			return "demo"
		case "BSQ_SESSION":
			return "BS-PM-demo"
		case "BSQ_ROLE":
			return "pm"
		}
		return ""
	})
	if !strings.Contains(hookOut.String(), "[done] PR #7 merged") {
		t.Fatalf("expected working hook to inject #1, got %q", hookOut.String())
	}

	var stdout, stderr bytes.Buffer
	code := runFleetCmdWithDeps([]string{"read", "--project", "demo", "--unread", "--mark-read"}, nil, &stdout, &stderr, fleetCmdDeps{})
	if code != 0 {
		t.Fatalf("first fleet read --unread --mark-read: code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[done] PR #7 merged") {
		t.Fatalf("expected #1 on first --unread --mark-read, got %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runFleetCmdWithDeps([]string{"read", "--project", "demo", "--unread"}, nil, &stdout, &stderr, fleetCmdDeps{})
	if code != 0 {
		t.Fatalf("second fleet read --unread: code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "no messages on board yet") {
		t.Fatalf("expected empty board after --mark-read, got %q", stdout.String())
	}
}

type cliFakeFleetRunner struct {
	fleet.FleetRunner
	hosts            []string
	localSessionErr  error
	remoteSessionErr map[string]error
}

func (f *cliFakeFleetRunner) ListHosts() ([]string, error) {
	return f.hosts, nil
}

func (f *cliFakeFleetRunner) ListSessions(host string) ([]bsq.RexSessionInfo, error) {
	if host == "local" && f.localSessionErr != nil {
		return nil, f.localSessionErr
	}
	if err := f.remoteSessionErr[host]; err != nil {
		return nil, err
	}
	return nil, nil
}
