package lsp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultDaemonIdleTimeout is the default idle duration before a warm per-worktree
// LSP daemon shuts down cleanly.
const DefaultDaemonIdleTimeout = 10 * time.Minute

// SocketPath returns the deterministic Unix domain socket path for a (root, serverName) pair.
// Filenames are kept compact to stay well within macOS/BSD 104-byte sun_path limits.
func SocketPath(stateDir, root, serverName string) string {
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		dir = os.TempDir()
	}
	absRoot := root
	if abs, err := filepath.Abs(root); err == nil {
		absRoot = abs
	}
	sum := sha256.Sum256([]byte(absRoot + "\x00" + serverName))
	tag := hex.EncodeToString(sum[:5])
	shortSrv := sanitiseServerTag(serverName)
	return filepath.Join(dir, fmt.Sprintf("bsqlsp-%s-%s.sock", tag, shortSrv))
}

func sanitiseServerTag(name string) string {
	switch name {
	case "typescript-language-server":
		return "tsls"
	default:
		var b strings.Builder
		for _, r := range name {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			}
			if b.Len() >= 8 {
				break
			}
		}
		if b.Len() == 0 {
			return "lsp"
		}
		return b.String()
	}
}

// CheckDaemon reports whether a daemon is actively accepting connections on socketPath.
func CheckDaemon(socketPath string) bool {
	if socketPath == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", socketPath, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// DaemonRequest is sent over the per-worktree Unix socket to the warm LSP daemon.
type DaemonRequest struct {
	Command     string `json:"command"` // "def", "refs", "hover", "syms", "ping", "shutdown"
	File        string `json:"file,omitempty"`
	Line        int    `json:"line,omitempty"`
	Col         int    `json:"col,omitempty"`
	Query       string `json:"query,omitempty"`
	IncludeDecl bool   `json:"include_decl,omitempty"`
}

// DaemonResponse is returned by the warm LSP daemon.
type DaemonResponse struct {
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Locations []NavLocation `json:"locations,omitempty"`
	Symbols   []SymbolEntry `json:"symbols,omitempty"`
	Hover     *HoverResult  `json:"hover,omitempty"`
}

// ServeDaemon runs a warm LSP daemon for spec in root, listening on socketPath
// until idleTimeout elapses, a "shutdown" request arrives, or ctx is cancelled.
func ServeDaemon(ctx context.Context, root string, spec ServerSpec, socketPath string, idleTimeout time.Duration) error {
	if idleTimeout <= 0 {
		idleTimeout = DefaultDaemonIdleTimeout
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// Remove stale socket if not active.
	if CheckDaemon(socketPath) {
		return nil
	}
	_ = os.Remove(socketPath)

	client, err := StartStdio(ctx, root, spec.Command)
	if err != nil {
		return err
	}
	initCtx, initCancel := context.WithTimeout(ctx, 20*time.Second)
	err = client.Initialize(initCtx)
	initCancel()
	if err != nil {
		_ = client.Close()
		return err
	}

	return ServeDaemonWithClient(ctx, client, spec, socketPath, idleTimeout)
}

// ServeDaemonWithClient runs the Unix socket server loop using an already-initialised Client.
// Exported for deterministic in-process testing.
func ServeDaemonWithClient(ctx context.Context, client *Client, spec ServerSpec, socketPath string, idleTimeout time.Duration) error {
	if idleTimeout <= 0 {
		idleTimeout = DefaultDaemonIdleTimeout
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	_ = os.Remove(socketPath)

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		_ = client.Close()
		return fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	_ = os.Chmod(socketPath, 0o600)

	defer func() {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		_ = client.Close()
	}()

	var mu sync.Mutex
	resetCh := make(chan struct{}, 1)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = ln.Close()
		})
	}

	// Idle timer + context/signal watcher.
	go func() {
		timer := time.NewTimer(idleTimeout)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				triggerStop()
				return
			case <-stopCh:
				return
			case <-resetCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idleTimeout)
			case <-timer.C:
				triggerStop()
				return
			}
		}
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			triggerStop()
		case <-stopCh:
		}
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-stopCh:
				return nil
			case <-ctx.Done():
				return nil
			default:
				return err
			}
		}
		select {
		case resetCh <- struct{}{}:
		default:
		}
		go handleDaemonConn(ctx, conn, client, spec, &mu, triggerStop)
	}
}

func handleDaemonConn(ctx context.Context, conn net.Conn, client *Client, spec ServerSpec, mu *sync.Mutex, triggerStop func()) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	reader := bufio.NewReader(conn)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return
	}
	var req DaemonRequest
	if err := json.Unmarshal(line, &req); err != nil {
		writeDaemonResp(conn, DaemonResponse{OK: false, Error: err.Error()})
		return
	}

	switch req.Command {
	case "ping":
		writeDaemonResp(conn, DaemonResponse{OK: true})
		return
	case "shutdown":
		writeDaemonResp(conn, DaemonResponse{OK: true})
		triggerStop()
		return
	}

	mu.Lock()
	defer mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	switch req.Command {
	case "def":
		locs, err := client.Definition(callCtx, spec, Target{File: req.File, Line: req.Line, Col: req.Col})
		if err != nil {
			writeDaemonResp(conn, DaemonResponse{OK: false, Error: err.Error()})
			return
		}
		writeDaemonResp(conn, DaemonResponse{OK: true, Locations: locs})
	case "refs":
		locs, err := client.References(callCtx, spec, Target{File: req.File, Line: req.Line, Col: req.Col}, req.IncludeDecl)
		if err != nil {
			writeDaemonResp(conn, DaemonResponse{OK: false, Error: err.Error()})
			return
		}
		writeDaemonResp(conn, DaemonResponse{OK: true, Locations: locs})
	case "hover":
		h, err := client.Hover(callCtx, spec, Target{File: req.File, Line: req.Line, Col: req.Col})
		if err != nil {
			writeDaemonResp(conn, DaemonResponse{OK: false, Error: err.Error()})
			return
		}
		writeDaemonResp(conn, DaemonResponse{OK: true, Hover: &h})
	case "syms":
		syms, err := client.Symbols(callCtx, spec, req.Query)
		if err != nil {
			writeDaemonResp(conn, DaemonResponse{OK: false, Error: err.Error()})
			return
		}
		writeDaemonResp(conn, DaemonResponse{OK: true, Symbols: syms})
	default:
		writeDaemonResp(conn, DaemonResponse{OK: false, Error: fmt.Sprintf("unknown daemon command %q", req.Command)})
	}
}

func writeDaemonResp(conn net.Conn, resp DaemonResponse) {
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	_, _ = conn.Write(b)
}

type daemonTransportError struct {
	err error
}

func (e *daemonTransportError) Error() string {
	return e.err.Error()
}

func (e *daemonTransportError) Unwrap() error {
	return e.err
}

// CallDaemon sends a single request to a running daemon at socketPath.
func CallDaemon(ctx context.Context, socketPath string, req DaemonRequest) (DaemonResponse, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return DaemonResponse{}, &daemonTransportError{err: err}
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return DaemonResponse{}, err
	}
	payload = append(payload, '\n')
	if _, err := conn.Write(payload); err != nil {
		return DaemonResponse{}, &daemonTransportError{err: err}
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return DaemonResponse{}, &daemonTransportError{err: err}
	}
	var resp DaemonResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return DaemonResponse{}, &daemonTransportError{err: err}
	}
	if !resp.OK {
		if resp.Error != "" {
			return resp, errors.New(resp.Error)
		}
		return resp, errors.New("daemon request failed")
	}
	return resp, nil
}

// StopDaemons sends a shutdown request to running warm LSP daemons for root
// (or all daemons in stateDir when all is true). It is a clean no-op if none are running.
func StopDaemons(ctx context.Context, stateDir, root string, all bool) (StopResult, error) {
	res := StopResult{
		Command: "stop",
		All:     all,
		Stopped: []string{},
	}
	if !all {
		res.Root = root
	}

	var candidates []string
	if all {
		dir := strings.TrimSpace(stateDir)
		if dir == "" {
			dir = os.TempDir()
		}
		matches, err := filepath.Glob(filepath.Join(dir, "bsqlsp-*.sock"))
		if err != nil {
			return res, err
		}
		candidates = matches
	} else if strings.TrimSpace(root) != "" {
		for _, spec := range DefaultRegistry() {
			candidates = append(candidates, SocketPath(stateDir, root, spec.Name))
		}
	}

	var errs []error
	for _, sock := range candidates {
		if !CheckDaemon(sock) {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := CallDaemon(callCtx, sock, DaemonRequest{Command: "shutdown"})
		cancel()
		if err != nil {
			var transportErr *daemonTransportError
			if errors.As(err, &transportErr) {
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(sock), err))
			continue
		}
		res.Stopped = append(res.Stopped, sock)
	}
	if len(errs) > 0 {
		return res, errors.Join(errs...)
	}
	return res, nil
}

// EnsureDaemon ensures a background daemon is running for (root, spec) and returns its socket path.
func EnsureDaemon(ctx context.Context, stateDir, root string, spec ServerSpec) (string, error) {
	sock := SocketPath(stateDir, root, spec.Name)
	if CheckDaemon(sock) {
		return sock, nil
	}

	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "", fmt.Errorf("resolve executable for lsp daemon: %w", err)
	}

	lockPath := sock + ".lock"
	lockFile, lockErr := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if lockErr == nil {
		defer func() {
			_ = lockFile.Close()
			_ = os.Remove(lockPath)
		}()
		// Double-check after acquiring lock.
		if CheckDaemon(sock) {
			return sock, nil
		}
		cmd := exec.Command(exe, "lsp", "_daemon", "--root", root, "--server", spec.Name, "--socket", sock)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		devNull, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if devNull != nil {
			cmd.Stdin = devNull
			cmd.Stdout = devNull
			cmd.Stderr = devNull
		}
		if err := cmd.Start(); err != nil {
			if devNull != nil {
				_ = devNull.Close()
			}
			return "", fmt.Errorf("spawn lsp daemon: %w", err)
		}
		if devNull != nil {
			_ = devNull.Close()
		}
		_ = cmd.Process.Release()
	}

	// Wait briefly for daemon socket to become ready.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if CheckDaemon(sock) {
			return sock, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("timed out waiting for lsp daemon socket %s", sock)
}

// QueryOptions configures high-level LSP navigation queries.
type QueryOptions struct {
	Root         string
	StateDir     string
	NoDaemon     bool
	IncludeDecl  bool
	Timeout      time.Duration
	LookPath     func(string) (string, error)
	SkipRecord   bool
	EnsureDaemon func(ctx context.Context, stateDir, root string, spec ServerSpec) (string, error)
}

func (o QueryOptions) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return 15 * time.Second
}

func (o QueryOptions) withClient(ctx context.Context, spec ServerSpec, req DaemonRequest, fn func(*Client) (DaemonResponse, error)) (DaemonResponse, bool, error) {
	if !o.NoDaemon && o.Root != "" {
		ensurer := o.EnsureDaemon
		if ensurer == nil {
			ensurer = EnsureDaemon
		}
		if sock, err := ensurer(ctx, o.StateDir, o.Root, spec); err == nil {
			resp, callErr := CallDaemon(ctx, sock, req)
			if callErr == nil {
				return resp, true, nil
			}
			var transportErr *daemonTransportError
			if !errors.As(callErr, &transportErr) {
				// Daemon responded with an application/LSP error; return immediately without stdio fallback.
				return resp, true, callErr
			}
		}
	}

	client, err := StartStdio(ctx, o.Root, spec.Command)
	if err != nil {
		return DaemonResponse{}, false, err
	}
	defer func() { _ = client.Close() }()
	if err := client.Initialize(ctx); err != nil {
		return DaemonResponse{}, false, err
	}
	resp, err := fn(client)
	return resp, false, err
}

func validateTargetFile(root, filePath string) error {
	absPath := filePath
	if !filepath.IsAbs(absPath) && root != "" {
		absPath = filepath.Join(root, absPath)
	}
	if info, err := os.Stat(absPath); err == nil && info.IsDir() {
		return fmt.Errorf("target path %q is a directory", filePath)
	}
	return nil
}

// QueryDefinition resolves definition locations for target, falling back gracefully
// when no matching language server is installed.
func QueryDefinition(ctx context.Context, target Target, opts QueryOptions) (NavResult, error) {
	start := time.Now()
	if err := validateTargetFile(opts.Root, target.File); err != nil {
		recordBestEffort(opts, "def", "", start, 0, false, false, err.Error())
		return NavResult{Command: "def", Available: false, Locations: []NavLocation{}}, err
	}
	spec, _, ok := DetectForFileWithLookup(opts.Root, target.File, opts.LookPath)
	if !ok {
		msg := missingServerMessage(spec, target.File)
		res := NavResult{Command: "def", Available: false, Server: spec.Name, Locations: []NavLocation{}, Message: msg}
		recordBestEffort(opts, "def", spec.Name, start, 0, false, false, "")
		return res, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, opts.timeout())
	defer cancel()

	req := DaemonRequest{Command: "def", File: target.File, Line: target.Line, Col: target.Col}
	resp, usedDaemon, err := opts.withClient(callCtx, spec, req, func(c *Client) (DaemonResponse, error) {
		locs, err := c.Definition(callCtx, spec, target)
		return DaemonResponse{OK: err == nil, Locations: locs}, err
	})
	if err != nil {
		recordBestEffort(opts, "def", spec.Name, start, 0, true, usedDaemon, err.Error())
		return NavResult{Command: "def", Available: true, Server: spec.Name, Locations: []NavLocation{}}, err
	}
	locs := resp.Locations
	if locs == nil {
		locs = []NavLocation{}
	}
	recordBestEffort(opts, "def", spec.Name, start, len(locs), true, usedDaemon, "")
	return NavResult{
		Command:   "def",
		Available: true,
		Server:    spec.Name,
		Locations: locs,
	}, nil
}

// QueryReferences resolves reference locations for target, falling back gracefully
// when no matching language server is installed.
func QueryReferences(ctx context.Context, target Target, opts QueryOptions) (NavResult, error) {
	start := time.Now()
	if err := validateTargetFile(opts.Root, target.File); err != nil {
		recordBestEffort(opts, "refs", "", start, 0, false, false, err.Error())
		return NavResult{Command: "refs", Available: false, Locations: []NavLocation{}}, err
	}
	spec, _, ok := DetectForFileWithLookup(opts.Root, target.File, opts.LookPath)
	if !ok {
		msg := missingServerMessage(spec, target.File)
		res := NavResult{Command: "refs", Available: false, Server: spec.Name, Locations: []NavLocation{}, Message: msg}
		recordBestEffort(opts, "refs", spec.Name, start, 0, false, false, "")
		return res, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, opts.timeout())
	defer cancel()

	req := DaemonRequest{Command: "refs", File: target.File, Line: target.Line, Col: target.Col, IncludeDecl: opts.IncludeDecl}
	resp, usedDaemon, err := opts.withClient(callCtx, spec, req, func(c *Client) (DaemonResponse, error) {
		locs, err := c.References(callCtx, spec, target, opts.IncludeDecl)
		return DaemonResponse{OK: err == nil, Locations: locs}, err
	})
	if err != nil {
		recordBestEffort(opts, "refs", spec.Name, start, 0, true, usedDaemon, err.Error())
		return NavResult{Command: "refs", Available: true, Server: spec.Name, Locations: []NavLocation{}}, err
	}
	locs := resp.Locations
	if locs == nil {
		locs = []NavLocation{}
	}
	recordBestEffort(opts, "refs", spec.Name, start, len(locs), true, usedDaemon, "")
	return NavResult{
		Command:   "refs",
		Available: true,
		Server:    spec.Name,
		Locations: locs,
	}, nil
}

// QueryHover fetches hover documentation/type info for target.
func QueryHover(ctx context.Context, target Target, opts QueryOptions) (HoverResult, error) {
	start := time.Now()
	if err := validateTargetFile(opts.Root, target.File); err != nil {
		recordBestEffort(opts, "hover", "", start, 0, false, false, err.Error())
		return HoverResult{Command: "hover", Available: false, File: target.File, Line: target.Line, Col: target.Col}, err
	}
	spec, _, ok := DetectForFileWithLookup(opts.Root, target.File, opts.LookPath)
	if !ok {
		msg := missingServerMessage(spec, target.File)
		res := HoverResult{
			Command:   "hover",
			Available: false,
			Server:    spec.Name,
			File:      target.File,
			Line:      target.Line,
			Col:       target.Col,
			Message:   msg,
		}
		recordBestEffort(opts, "hover", spec.Name, start, 0, false, false, "")
		return res, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, opts.timeout())
	defer cancel()

	req := DaemonRequest{Command: "hover", File: target.File, Line: target.Line, Col: target.Col}
	resp, usedDaemon, err := opts.withClient(callCtx, spec, req, func(c *Client) (DaemonResponse, error) {
		h, err := c.Hover(callCtx, spec, target)
		return DaemonResponse{OK: err == nil, Hover: &h}, err
	})
	if err != nil {
		recordBestEffort(opts, "hover", spec.Name, start, 0, true, usedDaemon, err.Error())
		return HoverResult{Command: "hover", Available: true, Server: spec.Name, File: target.File, Line: target.Line, Col: target.Col}, err
	}
	var out HoverResult
	if resp.Hover != nil {
		out = *resp.Hover
	} else {
		out = HoverResult{Command: "hover", Available: true, Server: spec.Name, File: target.File, Line: target.Line, Col: target.Col}
	}
	hits := 0
	if strings.TrimSpace(out.Contents) != "" {
		hits = 1
	}
	recordBestEffort(opts, "hover", spec.Name, start, hits, true, usedDaemon, "")
	return out, nil
}

// QuerySymbols searches workspace symbols matching query across installed workspace servers.
func QuerySymbols(ctx context.Context, query string, opts QueryOptions) (SymbolResult, error) {
	start := time.Now()
	specs := DetectWorkspaceServersWithLookup(opts.Root, opts.LookPath)
	if len(specs) == 0 {
		res := SymbolResult{
			Command:   "syms",
			Available: false,
			Query:     query,
			Symbols:   []SymbolEntry{},
			Message:   "no supported language server installed (checked gopls, ty, pyright-langserver, typescript-language-server)",
		}
		recordBestEffort(opts, "syms", "", start, 0, false, false, "")
		return res, nil
	}

	spec := specs[0]
	callCtx, cancel := context.WithTimeout(ctx, opts.timeout())
	defer cancel()

	req := DaemonRequest{Command: "syms", Query: query}
	resp, usedDaemon, err := opts.withClient(callCtx, spec, req, func(c *Client) (DaemonResponse, error) {
		syms, err := c.Symbols(callCtx, spec, query)
		return DaemonResponse{OK: err == nil, Symbols: syms}, err
	})
	if err != nil {
		recordBestEffort(opts, "syms", spec.Name, start, 0, true, usedDaemon, err.Error())
		return SymbolResult{Command: "syms", Available: true, Server: spec.Name, Query: query, Symbols: []SymbolEntry{}}, err
	}
	syms := resp.Symbols
	if syms == nil {
		syms = []SymbolEntry{}
	}
	recordBestEffort(opts, "syms", spec.Name, start, len(syms), true, usedDaemon, "")
	return SymbolResult{
		Command:   "syms",
		Available: true,
		Server:    spec.Name,
		Query:     query,
		Symbols:   syms,
	}, nil
}

func missingServerMessage(spec ServerSpec, filePath string) string {
	if spec.Name == "ty" {
		return fmt.Sprintf("language server \"ty\" (or \"pyright-langserver\") not installed for %s (graceful fallback)", filepath.Base(filePath))
	}
	if spec.Name != "" {
		return fmt.Sprintf("language server %q not installed for %s (graceful fallback)", spec.Name, filepath.Base(filePath))
	}
	return fmt.Sprintf("no supported language server for %s (graceful fallback)", filepath.Base(filePath))
}

func recordBestEffort(opts QueryOptions, cmd, server string, start time.Time, hits int, available, daemonUsed bool, errMsg string) {
	if opts.SkipRecord || strings.TrimSpace(opts.Root) == "" {
		return
	}
	_ = RecordEvent(opts.Root, TelemetryEvent{
		Timestamp:  time.Now().UTC(),
		Command:    cmd,
		Server:     server,
		Root:       opts.Root,
		DurationMs: time.Since(start).Milliseconds(),
		Hits:       hits,
		Available:  available,
		DaemonUsed: daemonUsed,
		Err:        errMsg,
	})
}
