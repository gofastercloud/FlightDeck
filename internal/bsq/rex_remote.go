package bsq

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

const defaultRexFallbackSession = "default"

var fallbackRPCIDSeq atomic.Uint64

// RexCommandRunner executes `rex` CLI commands and returns combined output.
type RexCommandRunner interface {
	RunRex(ctx context.Context, args []string) ([]byte, error)
}

type execRexCommandRunner struct{}

func (execRexCommandRunner) RunRex(ctx context.Context, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "rex", args...)
	return cmd.CombinedOutput()
}

// RexRemoteConfig configures timeouts, reconnect backoff, clock-skew tolerance,
// and the fallback Rex session for remote RPC operations.
type RexRemoteConfig struct {
	Timeout            time.Duration
	CPTimeout          time.Duration
	RunTimeout         time.Duration
	ReconnectInterval  time.Duration
	ReconnectTimeout   time.Duration
	ClockSkewTolerance time.Duration
	FallbackSession    string
}

// ResolveRexRemoteConfig resolves RexRemoteConfig with 4-tier precedence:
// explicit (> 0) -> getenv -> bsq.env/.bsq.env in workdir -> RFC-001 defaults.
func ResolveRexRemoteConfig(workdir string, explicit RexRemoteConfig, getenv func(string) string) RexRemoteConfig {
	durPtr := func(d time.Duration) *time.Duration {
		if d > 0 {
			return &d
		}
		return nil
	}

	fallbackSession := strings.TrimSpace(explicit.FallbackSession)
	if fallbackSession == "" {
		fallbackSession = defaultRexFallbackSession
	}

	return RexRemoteConfig{
		Timeout:            ResolveDurationConfig(durPtr(explicit.Timeout), workdir, EnvRexTimeout, DefaultRexTimeout, false, getenv),
		CPTimeout:          ResolveDurationConfig(durPtr(explicit.CPTimeout), workdir, EnvRexCPTimeout, DefaultRexCPTimeout, false, getenv),
		RunTimeout:         ResolveDurationConfig(durPtr(explicit.RunTimeout), workdir, EnvRexRunTimeout, DefaultRexRunTimeout, false, getenv),
		ReconnectInterval:  ResolveDurationConfig(durPtr(explicit.ReconnectInterval), workdir, EnvRexReconnectInterval, DefaultRexReconnectInterval, false, getenv),
		ReconnectTimeout:   ResolveDurationConfig(durPtr(explicit.ReconnectTimeout), workdir, EnvRexReconnectTimeout, DefaultRexReconnectTimeout, false, getenv),
		ClockSkewTolerance: ResolveDurationConfig(durPtr(explicit.ClockSkewTolerance), workdir, EnvClockSkewTolerance, DefaultClockSkewTolerance, true, getenv),
		FallbackSession:    fallbackSession,
	}
}

// RexRemoteOptions configures NewRexRemoteClient.
type RexRemoteOptions struct {
	Config RexRemoteConfig
	Runner RexCommandRunner
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	IDGen  func() string
}

// RexRemoteClient executes remote commands and atomic file transfers over `rex 1.0.1`.
type RexRemoteClient struct {
	cfg    RexRemoteConfig
	runner RexCommandRunner
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error
	idGen  func() string
}

// NewRexRemoteClient constructs a RexRemoteClient with defaults for unset options.
func NewRexRemoteClient(opts RexRemoteOptions) *RexRemoteClient {
	cfg := ResolveRexRemoteConfig("", opts.Config, nil)
	runner := opts.Runner
	if runner == nil {
		runner = execRexCommandRunner{}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}
	idGenFn := opts.IDGen
	if idGenFn == nil {
		idGenFn = defaultRPCIDGen
	}
	return &RexRemoteClient{
		cfg:    cfg,
		runner: runner,
		now:    nowFn,
		sleep:  sleepFn,
		idGen:  idGenFn,
	}
}

// ResolveLiveSession queries `rex -S <host> ls --json` and returns a live target
// session on host, preferring any managed `BS-*` session and otherwise falling back
// to the first live session. Returns a clear error when no live session exists.
func (c *RexRemoteClient) ResolveLiveSession(ctx context.Context, host string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", fmt.Errorf("rex remote: host is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultRexTimeout
	}
	lsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	lsOut, err := c.runner.RunRex(lsCtx, []string{"-S", host, "ls", "--json"})
	if err != nil {
		return "", fmt.Errorf("rex -S %s ls --json failed: %w", host, formatRexCmdErr(err, lsOut))
	}
	session := selectLiveRemoteSession(lsOut)
	if session == "" {
		return "", fmt.Errorf("no live Rex session found on %s (start one with `rex -S %s new` or `bsq up`)", host, host)
	}
	return session, nil
}

func selectLiveRemoteSession(lsOut []byte) string {
	var resp struct {
		Sessions []RexSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(lsOut, &resp); err != nil {
		return ""
	}
	var fallback string
	for _, s := range resp.Sessions {
		name := strings.TrimSpace(s.Label)
		if name == "" {
			name = strings.TrimSpace(s.SessionID)
		}
		if name == "" {
			continue
		}
		if IsManagedSessionName(name) {
			return name
		}
		if fallback == "" {
			fallback = name
		}
	}
	return fallback
}

// RemoteRunRequest describes a remote POSIX shell command to run via `rex run --wait`.
type RemoteRunRequest struct {
	Session         string
	Command         string
	Stdin           []byte
	CheckBlockChurn bool
}

// RemoteRunResult captures stdout, stderr, exit status, and block cleanup metadata.
type RemoteRunResult struct {
	Stdout       []byte
	Stderr       []byte
	ExitCode     int
	BlockID      string
	CleanedBlock bool
	Duration     time.Duration
}

// RemoteCommandError indicates that the remote command ran and exited with a non-zero code.
type RemoteCommandError struct {
	Host     string
	ExitCode int
	Stderr   []byte
	Err      error
}

func (e *RemoteCommandError) Error() string {
	msg := strings.TrimSpace(string(e.Stderr))
	if msg != "" {
		return fmt.Sprintf("remote command on %s exited with code %d: %s", e.Host, e.ExitCode, msg)
	}
	if e.Err != nil {
		if errMsg := strings.TrimSpace(e.Err.Error()); errMsg != "" {
			return fmt.Sprintf("remote command on %s exited with code %d: %s", e.Host, e.ExitCode, errMsg)
		}
	}
	return fmt.Sprintf("remote command on %s exited with code %d", e.Host, e.ExitCode)
}

func (e *RemoteCommandError) Unwrap() error {
	return e.Err
}

// Run executes req on host using the unified rex 1.0.1 RPC envelope:
// optional stdin upload via `rex cp`, `rex run --wait` (without `--keep-open`),
// atomic `rex cp` download of stdout (and stderr on non-zero exit), and best-effort cleanup.
func (c *RexRemoteClient) Run(ctx context.Context, host string, req RemoteRunRequest) (RemoteRunResult, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return RemoteRunResult{}, fmt.Errorf("rex remote: host is required")
	}
	if strings.TrimSpace(req.Command) == "" {
		return RemoteRunResult{}, fmt.Errorf("rex remote: command is required")
	}

	session := strings.TrimSpace(req.Session)
	if session == "" {
		session = strings.TrimSpace(c.cfg.FallbackSession)
	}
	if session == "" {
		session = defaultRexFallbackSession
	}

	start := c.now()
	id := sanitiseRPCID(c.idGen())
	outPath := fmt.Sprintf("/tmp/bsq-rpc-%s.out", id)
	outTmpPath := fmt.Sprintf("/tmp/bsq-rpc-%s.out.tmp", id)
	errPath := fmt.Sprintf("/tmp/bsq-rpc-%s.err", id)
	inPath := fmt.Sprintf("/tmp/bsq-rpc-%s.in", id)

	touchedRemote := false
	defer func() {
		if !touchedRemote {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
		defer cancel()
		cleanupCmd := fmt.Sprintf("rm -f %s %s %s %s", outPath, outTmpPath, errPath, inPath)
		cleanupArgs := []string{
			"-S", host,
			"--timeout", formatRexDuration(c.cfg.Timeout),
			"--autostart=false",
			"run", "-s", session, "--focus=false", "--wait", "--",
			"sh", "-c", cleanupCmd,
		}
		_, _ = c.runner.RunRex(cleanupCtx, cleanupArgs)
	}()

	if len(req.Stdin) > 0 {
		localIn, err := os.CreateTemp("", "bsq-rpc-in-*")
		if err != nil {
			return RemoteRunResult{}, fmt.Errorf("create local stdin temp file: %w", err)
		}
		localInPath := localIn.Name()
		defer os.Remove(localInPath)

		if _, err := localIn.Write(req.Stdin); err != nil {
			_ = localIn.Close()
			return RemoteRunResult{}, fmt.Errorf("write local stdin temp file: %w", err)
		}
		if err := localIn.Close(); err != nil {
			return RemoteRunResult{}, fmt.Errorf("close local stdin temp file: %w", err)
		}

		touchedRemote = true
		if err := c.CopyTo(ctx, host, localInPath, inPath); err != nil {
			return RemoteRunResult{}, fmt.Errorf("upload stdin payload: %w", err)
		}
	}

	script := buildRemoteRPCShellScript(req.Command, outPath, outTmpPath, errPath, inPath, len(req.Stdin) > 0)
	runArgs := []string{
		"-S", host,
		"--timeout", formatRexDuration(c.cfg.RunTimeout),
		"--autostart=false",
		"run", "-s", session, "--focus=false", "--wait", "--",
		"sh", "-c", script,
	}

	touchedRemote = true
	out, runErr := c.runWithReconnect(ctx, c.cfg.RunTimeout, func(attemptCtx context.Context) ([]byte, error) {
		rawOut, err := c.runner.RunRex(attemptCtx, runArgs)
		if err != nil {
			return rawOut, wrapRexRunnerErr(err, rawOut)
		}
		return rawOut, nil
	})

	result := RemoteRunResult{
		BlockID: parseBlockID(out),
	}

	if runErr != nil {
		if rc, ok := exitCodeFromError(runErr); ok && rc != 0 && !IsTransientTransportError(runErr) {
			result.ExitCode = rc
			result.Stdout = c.fetchRemoteFileBestEffort(host, outPath)
			result.Stderr = c.fetchRemoteFileBestEffort(host, errPath)
			if result.BlockID != "" {
				result.CleanedBlock = c.ensureBlockClosed(host, session, result.BlockID)
			}
			result.Duration = c.now().Sub(start)
			return result, &RemoteCommandError{
				Host:     host,
				ExitCode: rc,
				Stderr:   result.Stderr,
				Err:      runErr,
			}
		}
		result.Duration = c.now().Sub(start)
		return result, runErr
	}

	localOut, err := os.CreateTemp("", "bsq-rpc-out-*")
	if err != nil {
		result.Duration = c.now().Sub(start)
		return result, fmt.Errorf("create local stdout temp file: %w", err)
	}
	localOutPath := localOut.Name()
	_ = localOut.Close()
	defer os.Remove(localOutPath)

	if err := c.CopyFrom(ctx, host, outPath, localOutPath); err != nil {
		result.Duration = c.now().Sub(start)
		return result, fmt.Errorf("fetch remote stdout: %w", err)
	}
	stdoutBytes, err := os.ReadFile(localOutPath)
	if err != nil {
		result.Duration = c.now().Sub(start)
		return result, fmt.Errorf("read fetched stdout: %w", err)
	}
	result.Stdout = stdoutBytes

	if req.CheckBlockChurn && result.BlockID != "" {
		result.CleanedBlock = c.ensureBlockClosed(host, session, result.BlockID)
	}

	result.Duration = c.now().Sub(start)
	return result, nil
}

// CopyFrom atomically transfers remotePath on host to localPath via `rex cp`.
func (c *RexRemoteClient) CopyFrom(ctx context.Context, host, remotePath, localPath string) error {
	host = strings.TrimSpace(host)
	remotePath = strings.TrimSpace(remotePath)
	localPath = strings.TrimSpace(localPath)
	if host == "" || remotePath == "" || localPath == "" {
		return fmt.Errorf("rex remote copy-from: host, remotePath, and localPath are required")
	}

	args := []string{
		"-S", host,
		"--timeout", formatRexDuration(c.cfg.CPTimeout),
		"--autostart=false",
		"cp", ":" + remotePath, localPath,
	}
	_, err := c.runWithReconnect(ctx, c.cfg.CPTimeout, func(attemptCtx context.Context) ([]byte, error) {
		rawOut, err := c.runner.RunRex(attemptCtx, args)
		if err != nil {
			return rawOut, wrapRexRunnerErr(err, rawOut)
		}
		return rawOut, nil
	})
	return err
}

// CopyTo atomically transfers localPath to remotePath on host via `rex cp`.
func (c *RexRemoteClient) CopyTo(ctx context.Context, host, localPath, remotePath string) error {
	host = strings.TrimSpace(host)
	localPath = strings.TrimSpace(localPath)
	remotePath = strings.TrimSpace(remotePath)
	if host == "" || localPath == "" || remotePath == "" {
		return fmt.Errorf("rex remote copy-to: host, localPath, and remotePath are required")
	}

	args := []string{
		"-S", host,
		"--timeout", formatRexDuration(c.cfg.CPTimeout),
		"--autostart=false",
		"cp", localPath, ":" + remotePath,
	}
	_, err := c.runWithReconnect(ctx, c.cfg.CPTimeout, func(attemptCtx context.Context) ([]byte, error) {
		rawOut, err := c.runner.RunRex(attemptCtx, args)
		if err != nil {
			return rawOut, wrapRexRunnerErr(err, rawOut)
		}
		return rawOut, nil
	})
	return err
}

func (c *RexRemoteClient) fetchRemoteFileBestEffort(host, remotePath string) []byte {
	localFile, err := os.CreateTemp("", "bsq-rpc-fetch-*")
	if err != nil {
		return nil
	}
	localPath := localFile.Name()
	_ = localFile.Close()
	defer os.Remove(localPath)

	fetchCtx, cancel := context.WithTimeout(context.Background(), c.cfg.CPTimeout)
	defer cancel()
	if err := c.CopyFrom(fetchCtx, host, remotePath, localPath); err != nil {
		return nil
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		return nil
	}
	return data
}

func (c *RexRemoteClient) ensureBlockClosed(host, session, blockID string) bool {
	viewCtx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()

	viewPayload, err := json.Marshal(map[string]string{"session": session})
	if err != nil {
		return false
	}
	viewArgs := []string{
		"-S", host,
		"--timeout", formatRexDuration(c.cfg.Timeout),
		"--autostart=false",
		"api", "call", "session.view", string(viewPayload),
	}
	out, err := c.runner.RunRex(viewCtx, viewArgs)
	if err != nil {
		return false
	}

	var view rexViewResponse
	if err := json.Unmarshal(out, &view); err != nil {
		return false
	}
	if !viewContainsBlock(view, blockID) {
		return false
	}

	closeCtx, closeCancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer closeCancel()

	closePayload, err := json.Marshal(map[string]string{"block_id": blockID})
	if err != nil {
		return false
	}
	closeArgs := []string{
		"-S", host,
		"--timeout", formatRexDuration(c.cfg.Timeout),
		"--autostart=false",
		"api", "call", "block.close", string(closePayload),
	}
	if _, err := c.runner.RunRex(closeCtx, closeArgs); err != nil {
		return false
	}
	return true
}

func viewContainsBlock(view rexViewResponse, blockID string) bool {
	for _, w := range view.Windows {
		for _, l := range w.Layers {
			for _, b := range l.Blocks {
				if b.BlockID == blockID {
					return true
				}
			}
		}
	}
	return false
}

func (c *RexRemoteClient) runWithReconnect(ctx context.Context, attemptTimeout time.Duration, fn func(context.Context) ([]byte, error)) ([]byte, error) {
	start := c.now()
	delay := c.cfg.ReconnectInterval
	if delay <= 0 {
		delay = DefaultRexReconnectInterval
	}

	for {
		attemptCtx := ctx
		var cancel context.CancelFunc
		if attemptTimeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, attemptTimeout)
		}
		out, err := fn(attemptCtx)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil || !IsTransientTransportError(err) {
			return out, err
		}

		elapsed := c.now().Sub(start)
		if elapsed >= c.cfg.ReconnectTimeout {
			return out, err
		}

		sleepDur := delay
		if remaining := c.cfg.ReconnectTimeout - elapsed; sleepDur > remaining {
			sleepDur = remaining
		}
		if sleepDur <= 0 {
			return out, err
		}
		if sleepErr := c.sleep(ctx, sleepDur); sleepErr != nil {
			return out, sleepErr
		}
		delay *= 2
	}
}

// IsTransientTransportError reports whether err represents a transient Tailscale
// or Rex transport failure worth retrying, rather than a remote command exit,
// missing file, or invalid argument error.
func IsTransientTransportError(err error) bool {
	if err == nil {
		return false
	}
	var remoteErr *RemoteCommandError
	if errors.As(err, &remoteErr) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, nonTransient := range []string{
		"no such file or directory",
		"permission denied",
		"invalid argument",
		"unknown command",
		"unknown flag",
	} {
		if strings.Contains(msg, nonTransient) {
			return false
		}
	}

	if msg == "eof" {
		return true
	}

	for _, transient := range []string{
		"connection refused",
		"connection reset",
		"broken pipe",
		"unexpected eof",
		": eof",
		"i/o timeout",
		"network is unreachable",
		"host is unreachable",
		"no route to host",
		"tailscale",
		"transport",
		"dial tcp",
		"dial unix",
		"tls handshake timeout",
		"temporary failure",
		"context deadline exceeded",
	} {
		if strings.Contains(msg, transient) {
			return true
		}
	}
	return false
}

// ClockSkewResult holds the outcome of comparing a remote timestamp against
// the local clock within a configured tolerance.
type ClockSkewResult struct {
	AdjustedTS      time.Time
	Offset          time.Duration
	WithinTolerance bool
	Clamped         bool
}

// AdjustForClockSkew compares remoteTS against localNow. If remoteTS is ahead
// of localNow by at most tolerance, AdjustedTS is clamped to localNow so callers
// report "<1m ago" rather than negative or discarded ages.
func AdjustForClockSkew(remoteTS, localNow time.Time, tolerance time.Duration) ClockSkewResult {
	if remoteTS.IsZero() || localNow.IsZero() {
		return ClockSkewResult{AdjustedTS: remoteTS}
	}
	offset := localNow.Sub(remoteTS)
	absOffset := offset
	if absOffset < 0 {
		absOffset = -absOffset
	}
	within := tolerance >= 0 && absOffset <= tolerance
	adjusted := remoteTS
	clamped := false
	if remoteTS.After(localNow) && within {
		adjusted = localNow
		clamped = true
	}
	return ClockSkewResult{
		AdjustedTS:      adjusted,
		Offset:          offset,
		WithinTolerance: within,
		Clamped:         clamped,
	}
}

func buildRemoteRPCShellScript(command, outPath, outTmpPath, errPath, inPath string, hasStdin bool) string {
	redir := fmt.Sprintf("> %s 2> %s", outTmpPath, errPath)
	if hasStdin {
		redir = fmt.Sprintf("< %s %s", inPath, redir)
	}
	return fmt.Sprintf(
		"trap 'rm -f %s' EXIT\n{ %s\n} %s\nrc=$?\nmv -f %s %s 2>/dev/null || true\nexit \"$rc\"",
		outTmpPath,
		command,
		redir,
		outTmpPath,
		outPath,
	)
}

func parseBlockID(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func formatRexDuration(d time.Duration) string {
	if d <= 0 {
		return DefaultRexTimeout.String()
	}
	return d.String()
}

type rexRunnerError struct {
	err error
	out []byte
}

func wrapRexRunnerErr(err error, out []byte) error {
	if err == nil {
		return nil
	}
	return &rexRunnerError{err: err, out: out}
}

func (e *rexRunnerError) Error() string {
	return formatRexCmdErr(e.err, e.out).Error()
}

func (e *rexRunnerError) Unwrap() error {
	return e.err
}

type exitCoder interface {
	ExitCode() int
}

func exitCodeFromError(err error) (int, bool) {
	var ec exitCoder
	if errors.As(err, &ec) {
		return ec.ExitCode(), true
	}
	return 0, false
}

func defaultRPCIDGen() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	seq := fallbackRPCIDSeq.Add(1)
	return fmt.Sprintf("%x%08x", time.Now().UnixNano(), seq)
}

func sanitiseRPCID(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return defaultRPCIDGen()
	}
	return b.String()
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
