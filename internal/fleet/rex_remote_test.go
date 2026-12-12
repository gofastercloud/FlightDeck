package fleet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedRexCall struct {
	args []string
}

type mockRexRunner struct {
	mu      sync.Mutex
	calls   []recordedRexCall
	handler func(ctx context.Context, args []string) ([]byte, error)
}

func (m *mockRexRunner) RunRex(ctx context.Context, args []string) ([]byte, error) {
	m.mu.Lock()
	copied := slices.Clone(args)
	m.calls = append(m.calls, recordedRexCall{args: copied})
	m.mu.Unlock()

	if m.handler != nil {
		return m.handler(ctx, copied)
	}
	return nil, nil
}

func (m *mockRexRunner) recordedCalls() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]string, len(m.calls))
	for i, c := range m.calls {
		out[i] = slices.Clone(c.args)
	}
	return out
}

type mockExitError struct {
	code int
	msg  string
}

func (e mockExitError) Error() string {
	return e.msg
}

func (e mockExitError) ExitCode() int {
	return e.code
}

func TestRexRemoteRunHappyPath(t *testing.T) {
	t.Parallel()

	expectedOut := []byte("hello from hobby-pi\nline2\x00binary")
	runner := &mockRexRunner{}
	runner.handler = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case slices.Contains(args, "run"):
			if slices.Contains(args, "--keep-open") {
				t.Fatalf("unexpected --keep-open flag in args: %v", args)
			}
			script := args[len(args)-1]
			if strings.Contains(script, "rm -f /tmp/bsq-rpc-abc123.out ") {
				// Cleanup command.
				return nil, nil
			}
			if !strings.Contains(script, "trap 'rm -f /tmp/bsq-rpc-abc123.out.tmp' EXIT") {
				t.Fatalf("expected .out.tmp-only EXIT trap in script, got: %s", script)
			}
			return []byte("blk_happy_01\n"), nil
		case slices.Contains(args, "cp"):
			src := args[len(args)-2]
			dst := args[len(args)-1]
			if src != ":/tmp/bsq-rpc-abc123.out" {
				t.Fatalf("unexpected cp src: %s", src)
			}
			if err := os.WriteFile(dst, expectedOut, 0o600); err != nil {
				return nil, err
			}
			return nil, nil
		default:
			t.Fatalf("unexpected rex args: %v", args)
			return nil, nil
		}
	}

	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	client := NewRexRemoteClient(RexRemoteOptions{
		Runner: runner,
		IDGen:  func() string { return "abc123" },
		Now: func() time.Time {
			tNow := now
			now = now.Add(25 * time.Millisecond)
			return tNow
		},
	})

	res, err := client.Run(context.Background(), "hobby-pi", RemoteRunRequest{
		Session: "devops",
		Command: "echo hello",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected ExitCode 0, got %d", res.ExitCode)
	}
	if res.BlockID != "blk_happy_01" {
		t.Fatalf("expected BlockID blk_happy_01, got %q", res.BlockID)
	}
	if !bytes.Equal(res.Stdout, expectedOut) {
		t.Fatalf("stdout mismatch: got %q want %q", res.Stdout, expectedOut)
	}
	if res.Duration != 75*time.Millisecond {
		t.Fatalf("expected duration 75ms, got %v", res.Duration)
	}

	calls := runner.recordedCalls()
	if len(calls) != 3 {
		t.Fatalf("expected 3 rex calls (run, cp, cleanup), got %d: %v", len(calls), calls)
	}
	wantRunPrefix := []string{"-S", "hobby-pi", "--timeout", "30s", "--autostart=false", "run", "-s", "devops", "--focus=false", "--wait", "--", "sh", "-c"}
	if !slices.Equal(calls[0][:len(wantRunPrefix)], wantRunPrefix) {
		t.Fatalf("unexpected run args prefix: got %v want %v", calls[0], wantRunPrefix)
	}
	wantCP := []string{"-S", "hobby-pi", "--timeout", "15s", "--autostart=false", "cp", ":/tmp/bsq-rpc-abc123.out"}
	if !slices.Equal(calls[1][:len(wantCP)], wantCP) {
		t.Fatalf("unexpected cp args: got %v want %v", calls[1], wantCP)
	}
	cleanupScript := calls[2][len(calls[2])-1]
	if !strings.Contains(cleanupScript, "rm -f /tmp/bsq-rpc-abc123.out /tmp/bsq-rpc-abc123.out.tmp /tmp/bsq-rpc-abc123.err /tmp/bsq-rpc-abc123.in") {
		t.Fatalf("unexpected cleanup script: %s", cleanupScript)
	}
}

func TestRexRemoteRunWithStdinAndFallbackSession(t *testing.T) {
	t.Parallel()

	var uploadedStdin []byte
	runner := &mockRexRunner{}
	runner.handler = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case slices.Contains(args, "cp"):
			src := args[len(args)-2]
			dst := args[len(args)-1]
			if dst == ":/tmp/bsq-rpc-inid.in" {
				data, err := os.ReadFile(src)
				if err != nil {
					return nil, err
				}
				uploadedStdin = data
				return nil, nil
			}
			if src == ":/tmp/bsq-rpc-inid.out" {
				return nil, os.WriteFile(dst, []byte("ok"), 0o600)
			}
			t.Fatalf("unexpected cp args: %v", args)
		case slices.Contains(args, "run"):
			if !slices.Contains(args, "custom-rpc") {
				t.Fatalf("expected explicit fallback session custom-rpc, got %v", args)
			}
			script := args[len(args)-1]
			if strings.HasPrefix(script, "rm -f ") {
				return nil, nil
			}
			if !strings.Contains(script, "< /tmp/bsq-rpc-inid.in") {
				t.Fatalf("expected stdin redirection in script: %s", script)
			}
			return []byte("blk_stdin_01\n"), nil
		}
		return nil, nil
	}

	client := NewRexRemoteClient(RexRemoteOptions{
		Config: RexRemoteConfig{FallbackSession: "custom-rpc"},
		Runner: runner,
		IDGen:  func() string { return "inid" },
	})

	payload := []byte(`{"msg_id":"1234"}`)
	res, err := client.Run(context.Background(), "hobby-pi", RemoteRunRequest{
		Command: "cat",
		Stdin:   payload,
	})
	if err != nil {
		t.Fatalf("Run with stdin failed: %v", err)
	}
	if !bytes.Equal(uploadedStdin, payload) {
		t.Fatalf("uploaded stdin mismatch: got %q want %q", uploadedStdin, payload)
	}
	if string(res.Stdout) != "ok" {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
}

func TestRexRemoteRunDefaultsToDefaultSessionInsteadOfFDRPC(t *testing.T) {
	t.Parallel()

	var seenSessions []string
	runner := &mockRexRunner{
		handler: func(_ context.Context, args []string) ([]byte, error) {
			if slices.Contains(args, "_fd_rpc") {
				t.Fatalf("must never fall back to _fd_rpc, got %v", args)
			}
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f ") {
					return nil, nil
				}
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "-s" {
						seenSessions = append(seenSessions, args[i+1])
						break
					}
				}
				return []byte("blk_def_01\n"), nil
			case slices.Contains(args, "cp"):
				dst := args[len(args)-1]
				return nil, os.WriteFile(dst, []byte("ok"), 0o600)
			}
			return nil, nil
		},
	}
	client := NewRexRemoteClient(RexRemoteOptions{
		Runner: runner,
		IDGen:  func() string { return "def1" },
	})
	res, err := client.Run(context.Background(), "remote-host", RemoteRunRequest{
		Command: "echo hi",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if string(res.Stdout) != "ok" {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
	if len(seenSessions) != 1 || seenSessions[0] != "default" {
		t.Fatalf("expected session [default], got %v", seenSessions)
	}
}

func TestRexRemoteResolveLiveSession(t *testing.T) {
	t.Parallel()

	t.Run("prefers BS-* managed session", func(t *testing.T) {
		t.Parallel()
		runner := &mockRexRunner{
			handler: func(_ context.Context, args []string) ([]byte, error) {
				if !slices.Contains(args, "ls") || !slices.Contains(args, "--json") {
					return nil, fmt.Errorf("unexpected args: %v", args)
				}
				return []byte(`{"sessions":[{"session_id":"s1","label":"devops"},{"session_id":"s2","label":"BS-App"}]}`), nil
			},
		}
		client := NewRexRemoteClient(RexRemoteOptions{Runner: runner})
		sess, err := client.ResolveLiveSession(context.Background(), "remote-host")
		if err != nil {
			t.Fatalf("ResolveLiveSession failed: %v", err)
		}
		if sess != "BS-App" {
			t.Fatalf("got session %q, want %q", sess, "BS-App")
		}
	})

	t.Run("falls back to first live session or session_id", func(t *testing.T) {
		t.Parallel()
		runner := &mockRexRunner{
			handler: func(_ context.Context, args []string) ([]byte, error) {
				return []byte(`{"sessions":[{"session_id":"sess-42","label":""}]}`), nil
			},
		}
		client := NewRexRemoteClient(RexRemoteOptions{Runner: runner})
		sess, err := client.ResolveLiveSession(context.Background(), "remote-host")
		if err != nil {
			t.Fatalf("ResolveLiveSession failed: %v", err)
		}
		if sess != "sess-42" {
			t.Fatalf("got session %q, want %q", sess, "sess-42")
		}
	})

	t.Run("errors clearly when no live sessions exist", func(t *testing.T) {
		t.Parallel()
		runner := &mockRexRunner{
			handler: func(_ context.Context, args []string) ([]byte, error) {
				return []byte(`{"sessions":[]}`), nil
			},
		}
		client := NewRexRemoteClient(RexRemoteOptions{Runner: runner})
		_, err := client.ResolveLiveSession(context.Background(), "remote-host")
		if err == nil || !strings.Contains(err.Error(), "no live Rex session found on remote-host") {
			t.Fatalf("expected clear no-live-session error, got %v", err)
		}
	})
}

func TestRexRemoteRunNonZeroExitNoSpuriousRetry(t *testing.T) {
	t.Parallel()

	runAttempts := 0
	sleepCalled := false
	runner := &mockRexRunner{}
	runner.handler = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case slices.Contains(args, "run"):
			script := args[len(args)-1]
			if strings.HasPrefix(script, "rm -f ") {
				return nil, nil
			}
			runAttempts++
			return []byte("blk_fail_01\n"), mockExitError{code: 42, msg: "exit status 42"}
		case slices.Contains(args, "cp"):
			src := args[len(args)-2]
			dst := args[len(args)-1]
			switch src {
			case ":/tmp/bsq-rpc-failid.out":
				return nil, os.WriteFile(dst, []byte("partial out"), 0o600)
			case ":/tmp/bsq-rpc-failid.err":
				return nil, os.WriteFile(dst, []byte("boom on stderr\n"), 0o600)
			}
		case slices.Contains(args, "session.view"):
			return []byte(`{"session_id":"devops","windows":[]}`), nil
		}
		return nil, nil
	}

	client := NewRexRemoteClient(RexRemoteOptions{
		Runner: runner,
		IDGen:  func() string { return "failid" },
		Sleep: func(context.Context, time.Duration) error {
			sleepCalled = true
			return nil
		},
	})

	res, err := client.Run(context.Background(), "hobby-pi", RemoteRunRequest{
		Session: "devops",
		Command: "exit 42",
	})
	if err == nil {
		t.Fatal("expected error for non-zero remote exit")
	}
	if runAttempts != 1 || sleepCalled {
		t.Fatalf("expected no retry on remote command failure (attempts=%d sleepCalled=%v)", runAttempts, sleepCalled)
	}

	var cmdErr *RemoteCommandError
	if !errors.As(err, &cmdErr) {
		t.Fatalf("expected *RemoteCommandError, got %T (%v)", err, err)
	}
	if cmdErr.ExitCode != 42 || cmdErr.Host != "hobby-pi" {
		t.Fatalf("unexpected RemoteCommandError: %+v", cmdErr)
	}
	if string(res.Stderr) != "boom on stderr\n" || string(res.Stdout) != "partial out" {
		t.Fatalf("unexpected result stdout/stderr: %+v", res)
	}
}

func TestRexRemoteBlockChurnGuard(t *testing.T) {
	t.Parallel()

	t.Run("closes lingering block", func(t *testing.T) {
		t.Parallel()
		closedBlock := ""
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f ") {
					return nil, nil
				}
				return []byte("blk_lingering\n"), nil
			case slices.Contains(args, "cp"):
				dst := args[len(args)-1]
				return nil, os.WriteFile(dst, []byte("ok"), 0o600)
			case slices.Contains(args, "session.view"):
				return []byte(`{"windows":[{"layers":[{"blocks":[{"block_id":"blk_lingering","label":"rpc"}]}]}]}`), nil
			case slices.Contains(args, "block.close"):
				closedBlock = args[len(args)-1]
				return []byte(`{}`), nil
			}
			return nil, nil
		}

		client := NewRexRemoteClient(RexRemoteOptions{
			Runner: runner,
			IDGen:  func() string { return "churn1" },
		})
		res, err := client.Run(context.Background(), "hobby-pi", RemoteRunRequest{
			Session:         "devops",
			Command:         "echo ok",
			CheckBlockChurn: true,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if !res.CleanedBlock {
			t.Fatal("expected CleanedBlock=true when block lingered")
		}
		if !strings.Contains(closedBlock, `"blk_lingering"`) {
			t.Fatalf("expected block.close for blk_lingering, got %q", closedBlock)
		}
	})

	t.Run("does not close auto-closed block", func(t *testing.T) {
		t.Parallel()
		closeCalled := false
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f ") {
					return nil, nil
				}
				return []byte("blk_auto_closed\n"), nil
			case slices.Contains(args, "cp"):
				dst := args[len(args)-1]
				return nil, os.WriteFile(dst, []byte("ok"), 0o600)
			case slices.Contains(args, "session.view"):
				return []byte(`{"windows":[{"layers":[{"blocks":[{"block_id":"blk_other","label":"main"}]}]}]}`), nil
			case slices.Contains(args, "block.close"):
				closeCalled = true
				return nil, nil
			}
			return nil, nil
		}

		client := NewRexRemoteClient(RexRemoteOptions{
			Runner: runner,
			IDGen:  func() string { return "churn2" },
		})
		res, err := client.Run(context.Background(), "hobby-pi", RemoteRunRequest{
			Session:         "devops",
			Command:         "echo ok",
			CheckBlockChurn: true,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if res.CleanedBlock || closeCalled {
			t.Fatalf("did not expect block.close when block already auto-closed (CleanedBlock=%v closeCalled=%v)", res.CleanedBlock, closeCalled)
		}
	})
}

func TestRexRemoteReconnectBackoff(t *testing.T) {
	t.Parallel()

	t.Run("retries transient error with exponential backoff and succeeds", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
		var sleeps []time.Duration
		attempts := 0

		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			attempts++
			if attempts <= 2 {
				return []byte("tailscale: connection reset by peer"), mockExitError{code: 1, msg: "exit status 1"}
			}
			return nil, nil
		}

		client := NewRexRemoteClient(RexRemoteOptions{
			Runner: runner,
			Now:    func() time.Time { return now },
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				now = now.Add(d)
				return nil
			},
		})

		if err := client.CopyTo(context.Background(), "hobby-pi", "/tmp/a", "/tmp/b"); err != nil {
			t.Fatalf("expected CopyTo to succeed after retries, got: %v", err)
		}
		wantSleeps := []time.Duration{5 * time.Second, 10 * time.Second}
		if !slices.Equal(sleeps, wantSleeps) {
			t.Fatalf("unexpected backoff sleeps: got %v want %v", sleeps, wantSleeps)
		}
	})

	t.Run("stops at ReconnectTimeout", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
		var sleeps []time.Duration

		runner := &mockRexRunner{
			handler: func(context.Context, []string) ([]byte, error) {
				return nil, errors.New("dial tcp: i/o timeout")
			},
		}

		client := NewRexRemoteClient(RexRemoteOptions{
			Runner: runner,
			Now:    func() time.Time { return now },
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				now = now.Add(d)
				return nil
			},
		})

		err := client.CopyFrom(context.Background(), "hobby-pi", "/tmp/a", "/tmp/b")
		if err == nil {
			t.Fatal("expected error when ReconnectTimeout expires")
		}
		wantSleeps := []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second}
		if !slices.Equal(sleeps, wantSleeps) {
			t.Fatalf("unexpected bounded sleeps: got %v want %v", sleeps, wantSleeps)
		}
	})

	t.Run("stops immediately on context cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		runner := &mockRexRunner{
			handler: func(context.Context, []string) ([]byte, error) {
				cancel()
				return nil, errors.New("connection refused")
			},
		}
		sleepCalled := false
		client := NewRexRemoteClient(RexRemoteOptions{
			Runner: runner,
			Sleep: func(context.Context, time.Duration) error {
				sleepCalled = true
				return nil
			},
		})
		if err := client.CopyFrom(ctx, "hobby-pi", "/tmp/a", "/tmp/b"); err == nil {
			t.Fatal("expected error on cancelled context")
		}
		if sleepCalled {
			t.Fatal("expected no sleep after context cancellation")
		}
	})
}

func TestIsTransientTransportError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"remote command error", &RemoteCommandError{Host: "hobby-pi", ExitCode: 1, Stderr: []byte("connection refused")}, false},
		{"context canceled", context.Canceled, false},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"no such file", errors.New("open /tmp/x: no such file or directory"), false},
		{"unknown command", errors.New(`unknown command "ls" for "rex server"`), false},
		{"typeof false positive guard", errors.New("typeof error"), false},
		{"io.EOF", io.EOF, true},
		{"io.ErrUnexpectedEOF", io.ErrUnexpectedEOF, true},
		{"bare eof", errors.New("EOF"), true},
		{"colon eof", errors.New("read: EOF"), true},
		{"connection refused", errors.New("dial tcp 100.64.0.1:443: connection refused"), true},
		{"broken pipe", errors.New("write: broken pipe"), true},
		{"unexpected eof", errors.New("unexpected EOF"), true},
		{"tailscale transport", errors.New("tailscale node unreachable"), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsTransientTransportError(tc.err); got != tc.want {
				t.Fatalf("IsTransientTransportError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestAdjustForClockSkew(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	tol := 5 * time.Second

	t.Run("behind within tolerance", func(t *testing.T) {
		t.Parallel()
		remote := now.Add(-2 * time.Second)
		res := AdjustForClockSkew(remote, now, tol)
		if !res.WithinTolerance || res.Clamped || !res.AdjustedTS.Equal(remote) || res.Offset != 2*time.Second {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("ahead within tolerance clamps to localNow", func(t *testing.T) {
		t.Parallel()
		remote := now.Add(47 * time.Millisecond)
		res := AdjustForClockSkew(remote, now, tol)
		if !res.WithinTolerance || !res.Clamped || !res.AdjustedTS.Equal(now) {
			t.Fatalf("expected clamped result, got %+v", res)
		}
	})

	t.Run("ahead beyond tolerance is flagged and not clamped", func(t *testing.T) {
		t.Parallel()
		remote := now.Add(10 * time.Second)
		res := AdjustForClockSkew(remote, now, tol)
		if res.WithinTolerance || res.Clamped || !res.AdjustedTS.Equal(remote) {
			t.Fatalf("expected unclamped out-of-tolerance result, got %+v", res)
		}
	})

	t.Run("zero timestamp", func(t *testing.T) {
		t.Parallel()
		res := AdjustForClockSkew(time.Time{}, now, tol)
		if res.WithinTolerance || res.Clamped || !res.AdjustedTS.IsZero() {
			t.Fatalf("expected zero result, got %+v", res)
		}
	})
}

func TestResolveRexRemoteConfigPrecedence(t *testing.T) {
	t.Parallel()

	workdir := t.TempDir()
	envFile := filepath.Join(workdir, "bsq.env")
	err := os.WriteFile(envFile, []byte(`
BSQ_REX_TIMEOUT=8s
BSQ_REX_CP_TIMEOUT=20s
BSQ_CLOCK_SKEW_TOLERANCE=7s
`), 0o600)
	if err != nil {
		t.Fatalf("write bsq.env: %v", err)
	}

	getenv := func(k string) string {
		if k == "BSQ_REX_CP_TIMEOUT" {
			return "25s"
		}
		return ""
	}

	cfg := ResolveRexRemoteConfig(workdir, RexRemoteConfig{
		Timeout:         12 * time.Second, // explicit beats env and bsq.env
		FallbackSession: "custom_rpc",
	}, getenv)

	if cfg.Timeout != 12*time.Second {
		t.Fatalf("expected explicit Timeout 12s, got %v", cfg.Timeout)
	}
	if cfg.CPTimeout != 25*time.Second {
		t.Fatalf("expected env CPTimeout 25s, got %v", cfg.CPTimeout)
	}
	if cfg.ClockSkewTolerance != 7*time.Second {
		t.Fatalf("expected bsq.env ClockSkewTolerance 7s, got %v", cfg.ClockSkewTolerance)
	}
	if cfg.RunTimeout != 30*time.Second || cfg.ReconnectInterval != 5*time.Second || cfg.ReconnectTimeout != 30*time.Second {
		t.Fatalf("unexpected default durations: %+v", cfg)
	}
	if cfg.FallbackSession != "custom_rpc" {
		t.Fatalf("expected custom_rpc fallback session, got %q", cfg.FallbackSession)
	}
}
