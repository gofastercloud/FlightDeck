package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_LSP_HELPER") == "1" {
		runFakeLSPServer(os.Stdin, os.Stdout, nil)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestParseTargetAndPosition(t *testing.T) {
	t.Parallel()
	tgt, err := ParseTarget("internal/foo/bar.go:12:5")
	if err != nil {
		t.Fatalf("ParseTarget unexpected error: %v", err)
	}
	if tgt.File != "internal/foo/bar.go" || tgt.Line != 12 || tgt.Col != 5 {
		t.Fatalf("unexpected target: %+v", tgt)
	}
	pos := tgt.ToLSPPosition()
	if pos.Line != 11 || pos.Character != 4 {
		t.Fatalf("expected 0-based (11,4), got %+v", pos)
	}

	invalid := []string{"", "foo.go", "foo.go:10", ":10:1", "foo.go:0:1", "foo.go:1:0", "foo.go:abc:1"}
	for _, spec := range invalid {
		if _, err := ParseTarget(spec); err == nil {
			t.Errorf("expected error for invalid target %q", spec)
		}
	}
}

func TestFramingRoundTrip(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	req := Request{JSONRPC: "2.0", ID: 7, Method: "textDocument/hover", Params: map[string]int{"x": 1}}
	if err := WriteMessage(&buf, req); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	raw, err := ReadMessage(bufio.NewReader(&buf))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	var got Request
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.ID != 7 || got.Method != "textDocument/hover" {
		t.Fatalf("unexpected decoded request: %+v", got)
	}
}

func TestDetectForFileAndWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeLookup := func(installed ...string) func(string) (string, error) {
		set := map[string]bool{}
		for _, b := range installed {
			set[b] = true
		}
		return func(name string) (string, error) {
			if set[name] {
				return "/usr/local/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}

	// Go installed
	spec, bin, ok := DetectForFileWithLookup(root, "main.go", fakeLookup("gopls"))
	if !ok || spec.Name != "gopls" || bin != "/usr/local/bin/gopls" {
		t.Fatalf("expected gopls, got spec=%+v bin=%q ok=%v", spec, bin, ok)
	}

	// Python prefers ty over pyright when both installed
	spec, _, ok = DetectForFileWithLookup(root, "app.py", fakeLookup("ty", "pyright-langserver"))
	if !ok || spec.Name != "ty" {
		t.Fatalf("expected ty, got spec=%+v ok=%v", spec, ok)
	}

	// Python falls back to pyright when ty absent
	spec, _, ok = DetectForFileWithLookup(root, "app.py", fakeLookup("pyright-langserver"))
	if !ok || spec.Name != "pyright" {
		t.Fatalf("expected pyright, got spec=%+v ok=%v", spec, ok)
	}

	// Missing server for known language returns (spec, "", false)
	spec, bin, ok = DetectForFileWithLookup(root, "index.ts", fakeLookup())
	if ok || bin != "" || spec.Name != "typescript-language-server" {
		t.Fatalf("expected missing typescript-language-server, got spec=%+v bin=%q ok=%v", spec, bin, ok)
	}

	// Unknown extension
	spec, _, ok = DetectForFileWithLookup(root, "README.md", fakeLookup("gopls"))
	if ok || spec.Name != "" {
		t.Fatalf("expected empty spec for .md, got spec=%+v ok=%v", spec, ok)
	}

	// Workspace servers prefer root marker match (go.mod -> gopls)
	ws := DetectWorkspaceServersWithLookup(root, fakeLookup("ty", "gopls"))
	if len(ws) != 1 || ws[0].Name != "gopls" {
		t.Fatalf("expected gopls workspace match, got %+v", ws)
	}
}

func TestClientLifecycleInProcessPipe(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	srcFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(srcFile, []byte("package main\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var initCount atomic.Int32
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		runFakeLSPServer(c2sR, s2cW, &initCount)
		_ = s2cW.Close()
	}()

	client := NewClient(root, s2cR, c2sW)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if initCount.Load() != 1 {
		t.Fatalf("expected 1 initialize call, got %d", initCount.Load())
	}

	spec := DefaultRegistry()[0] // gopls
	tgt := Target{File: "main.go", Line: 2, Col: 6}

	defs, err := client.Definition(ctx, spec, tgt)
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if len(defs) != 1 || defs[0].File != "main.go" || defs[0].Line != 2 || defs[0].Col != 6 {
		t.Fatalf("unexpected defs: %+v", defs)
	}

	refs, err := client.References(ctx, spec, tgt, true)
	if err != nil {
		t.Fatalf("References: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("expected 2 refs, got %+v", refs)
	}

	hov, err := client.Hover(ctx, spec, tgt)
	if err != nil {
		t.Fatalf("Hover: %v", err)
	}
	if !strings.Contains(hov.Contents, "func Hello()") {
		t.Fatalf("unexpected hover contents: %q", hov.Contents)
	}

	syms, err := client.Symbols(ctx, spec, "Hello")
	if err != nil {
		t.Fatalf("Symbols: %v", err)
	}
	if len(syms) != 1 || syms[0].Name != "Hello" || syms[0].Kind != "func" {
		t.Fatalf("unexpected symbols: %+v", syms)
	}

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-serverDone
}

func waitForDaemon(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if CheckDaemon(sock) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon socket did not become ready")
}

func TestDaemonSocketRoundTripAndReuse(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	srcFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(srcFile, []byte("package main\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Keep socket path short for macOS 104-byte sun_path limit.
	sockDir, err := os.MkdirTemp("", "bsqlsp-t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := SocketPath(sockDir, root, "gopls")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var initCount atomic.Int32
	go func() {
		runFakeLSPServer(c2sR, s2cW, &initCount)
		_ = s2cW.Close()
	}()

	client := NewClient(root, s2cR, c2sW)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	spec := DefaultRegistry()[0]
	daemonErr := make(chan error, 1)
	go func() {
		daemonErr <- ServeDaemonWithClient(ctx, client, spec, sock, 5*time.Second)
	}()

	// Wait for socket to listen.
	waitForDaemon(t, sock)

	// Two sequential calls reuse the warm daemon without re-initializing.
	for i := 0; i < 2; i++ {
		resp, err := CallDaemon(ctx, sock, DaemonRequest{
			Command: "def",
			File:    "main.go",
			Line:    2,
			Col:     6,
		})
		if err != nil {
			t.Fatalf("CallDaemon #%d: %v", i, err)
		}
		if len(resp.Locations) != 1 || resp.Locations[0].Line != 2 {
			t.Fatalf("unexpected daemon locations #%d: %+v", i, resp.Locations)
		}
	}
	if initCount.Load() != 1 {
		t.Fatalf("expected warm daemon to initialize once, got %d", initCount.Load())
	}

	if _, err := CallDaemon(ctx, sock, DaemonRequest{Command: "shutdown"}); err != nil {
		t.Fatalf("shutdown daemon: %v", err)
	}
	if err := <-daemonErr; err != nil {
		t.Fatalf("ServeDaemonWithClient exited with error: %v", err)
	}
}

func TestQueryGracefulFallbackWhenMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	noBins := func(string) (string, error) { return "", errors.New("not found") }

	ctx := context.Background()
	defRes, err := QueryDefinition(ctx, Target{File: "main.go", Line: 1, Col: 1}, QueryOptions{
		Root:     root,
		LookPath: noBins,
	})
	if err != nil {
		t.Fatalf("expected nil error on missing server, got %v", err)
	}
	if defRes.Available || defRes.Server != "gopls" || defRes.Message == "" {
		t.Fatalf("unexpected fallback NavResult: %+v", defRes)
	}

	symRes, err := QuerySymbols(ctx, "Foo", QueryOptions{
		Root:     root,
		LookPath: noBins,
	})
	if err != nil {
		t.Fatalf("expected nil error on missing syms server, got %v", err)
	}
	if symRes.Available || symRes.Message == "" {
		t.Fatalf("unexpected fallback SymbolResult: %+v", symRes)
	}
}

func TestTelemetryRecordAndLoad(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Missing file returns empty summary without error.
	empty, err := LoadTelemetry(root, nil)
	if err != nil || empty.TotalCalls != 0 {
		t.Fatalf("expected empty summary, got %+v err=%v", empty, err)
	}

	t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)

	if err := RecordEvent(root, TelemetryEvent{
		Timestamp:  t1,
		Command:    "def",
		Server:     "gopls",
		DurationMs: 12,
		Hits:       1,
		Available:  true,
		DaemonUsed: true,
	}); err != nil {
		t.Fatalf("RecordEvent 1: %v", err)
	}
	if err := RecordEvent(root, TelemetryEvent{
		Timestamp:  t2,
		Command:    "refs",
		Server:     "gopls",
		DurationMs: 28,
		Hits:       3,
		Available:  true,
	}); err != nil {
		t.Fatalf("RecordEvent 2: %v", err)
	}
	// Miss should not add savings.
	if err := RecordEvent(root, TelemetryEvent{
		Timestamp:  t2,
		Command:    "hover",
		Server:     "ty",
		DurationMs: 5,
		Hits:       0,
		Available:  false,
	}); err != nil {
		t.Fatalf("RecordEvent 3: %v", err)
	}

	sum, err := LoadTelemetry(root, nil)
	if err != nil {
		t.Fatalf("LoadTelemetry: %v", err)
	}
	if sum.TotalCalls != 3 || sum.Hits != 2 || sum.DaemonCalls != 1 {
		t.Fatalf("unexpected summary counts: %+v", sum)
	}
	if sum.EstToolCallsSaved != 5 || sum.EstTokensSaved != 3200 {
		t.Fatalf("unexpected savings: %+v", sum)
	}
	if sum.ByServer["gopls"] != 2 || sum.ByServer["ty"] != 1 {
		t.Fatalf("unexpected ByServer: %+v", sum.ByServer)
	}

	// Since filter excludes t1.
	since := t1.Add(time.Hour)
	filtered, err := LoadTelemetry(root, &since)
	if err != nil {
		t.Fatalf("LoadTelemetry since: %v", err)
	}
	if filtered.TotalCalls != 2 || filtered.EstTokensSaved != 2000 {
		t.Fatalf("unexpected filtered summary: %+v", filtered)
	}
}

// runFakeLSPServer implements a minimal JSON-RPC 2.0 LSP server for tests.
func runFakeLSPServer(r io.Reader, w io.Writer, initCount *atomic.Int32) {
	br := bufio.NewReader(r)
	for {
		raw, err := ReadMessage(br)
		if err != nil {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			if initCount != nil {
				initCount.Add(1)
			}
			// Also test server-initiated request handling by sending workspace/configuration.
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      999,
				"method":  "workspace/configuration",
				"params":  map[string]any{},
			})
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"capabilities": map[string]any{
						"definitionProvider":      true,
						"referencesProvider":      true,
						"hoverProvider":           true,
						"workspaceSymbolProvider": true,
					},
				},
			})
		case "textDocument/definition":
			var p TextDocumentPositionParams
			_ = json.Unmarshal(req.Params, &p)
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": []Location{
					{
						URI: p.TextDocument.URI,
						Range: Range{
							Start: p.Position,
							End:   Position{Line: p.Position.Line, Character: p.Position.Character + 5},
						},
					},
				},
			})
		case "textDocument/references":
			var p ReferenceParams
			_ = json.Unmarshal(req.Params, &p)
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": []Location{
					{URI: p.TextDocument.URI, Range: Range{Start: p.Position, End: p.Position}},
					{URI: p.TextDocument.URI, Range: Range{Start: Position{Line: 10, Character: 2}, End: Position{Line: 10, Character: 7}}},
				},
			})
		case "textDocument/hover":
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"contents": map[string]string{
						"kind":  "markdown",
						"value": "```go\nfunc Hello()\n```",
					},
				},
			})
		case "workspace/symbol":
			var p struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(req.Params, &p)
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": []SymbolInformation{
					{
						Name:          p.Query,
						Kind:          12,
						ContainerName: "main",
						Location: Location{
							URI:   "file:///tmp/main.go",
							Range: Range{Start: Position{Line: 1, Character: 5}, End: Position{Line: 1, Character: 10}},
						},
					},
				},
			})
		case "shutdown":
			_ = WriteMessage(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  nil,
			})
		case "exit":
			return
		}
	}
}

func TestDaemonAppErrorNoStdioFallbackAndTelemetry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sockDir, err := os.MkdirTemp("", "bsqlsp-err-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "app-err.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadBytes('\n')
			writeDaemonResp(conn, DaemonResponse{OK: false, Error: "lsp rpc error -32602: invalid params"})
			_ = conn.Close()
		}
	}()

	_, err = QueryDefinition(context.Background(), Target{File: "main.go", Line: 1, Col: 1}, QueryOptions{
		Root:     root,
		StateDir: sockDir,
		LookPath: func(name string) (string, error) {
			if name == "gopls" {
				return "/nonexistent/gopls", nil
			}
			return "", errors.New("not found")
		},
		EnsureDaemon: func(context.Context, string, string, ServerSpec) (string, error) {
			return sock, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "lsp rpc error -32602") {
		t.Fatalf("expected daemon app error without stdio fallback, got %v", err)
	}

	sum, err := LoadTelemetry(root, nil)
	if err != nil {
		t.Fatalf("LoadTelemetry: %v", err)
	}
	if sum.TotalCalls != 1 || sum.DaemonCalls != 1 {
		t.Fatalf("expected daemon_used=true in telemetry, got %+v", sum)
	}

	// Transport error (missing socket) should wrap daemonTransportError.
	_, callErr := CallDaemon(context.Background(), filepath.Join(sockDir, "missing.sock"), DaemonRequest{Command: "ping"})
	var transportErr *daemonTransportError
	if !errors.As(callErr, &transportErr) {
		t.Fatalf("expected daemonTransportError for missing socket, got %v", callErr)
	}
}

func TestStopDaemons(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sockDir, err := os.MkdirTemp("", "bsqlsp-stop-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	startFakeDaemon := func(r string) (string, chan error) {
		sock := SocketPath(sockDir, r, "gopls")
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		go func() {
			runFakeLSPServer(c2sR, s2cW, nil)
			_ = s2cW.Close()
		}()
		client := NewClient(r, s2cR, c2sW)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		if err := client.Initialize(ctx); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		errCh := make(chan error, 1)
		go func() {
			errCh <- ServeDaemonWithClient(ctx, client, DefaultRegistry()[0], sock, 10*time.Second)
		}()
		waitForDaemon(t, sock)
		return sock, errCh
	}

	sock1, errCh1 := startFakeDaemon(root)
	res, err := StopDaemons(context.Background(), sockDir, root, false)
	if err != nil {
		t.Fatalf("StopDaemons: %v", err)
	}
	if len(res.Stopped) != 1 || res.Stopped[0] != sock1 {
		t.Fatalf("unexpected stopped list: %+v", res)
	}
	if err := <-errCh1; err != nil {
		t.Fatalf("daemon exit: %v", err)
	}

	// Stopping when none running is a clean no-op.
	res2, err := StopDaemons(context.Background(), sockDir, root, false)
	if err != nil || len(res2.Stopped) != 0 {
		t.Fatalf("expected clean no-op, got res=%+v err=%v", res2, err)
	}

	// --all stops any running daemon in stateDir.
	otherRoot := t.TempDir()
	sock2, errCh2 := startFakeDaemon(otherRoot)
	resAll, err := StopDaemons(context.Background(), sockDir, "", true)
	if err != nil {
		t.Fatalf("StopDaemons --all: %v", err)
	}
	if len(resAll.Stopped) != 1 || resAll.Stopped[0] != sock2 {
		t.Fatalf("unexpected --all stopped list: %+v", resAll)
	}
	if err := <-errCh2; err != nil {
		t.Fatalf("daemon2 exit: %v", err)
	}
}

func TestDirectoryTargetValidationAndPythonHint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	extlessDir := filepath.Join(root, "cmd", "bsq")
	goExtDir := filepath.Join(root, "pkg.go")
	if err := os.MkdirAll(extlessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goExtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	hasGopls := func(name string) (string, error) {
		if name == "gopls" {
			return "/usr/local/bin/gopls", nil
		}
		return "", errors.New("not found")
	}
	if _, _, ok := DetectForFileWithLookup(root, "pkg.go", hasGopls); ok {
		t.Fatal("expected DetectForFileWithLookup to reject directory even with .go extension")
	}

	for _, fn := range []func() error{
		func() error {
			_, err := QueryDefinition(context.Background(), Target{File: "cmd/bsq", Line: 1, Col: 1}, QueryOptions{Root: root, LookPath: hasGopls})
			return err
		},
		func() error {
			_, err := QueryReferences(context.Background(), Target{File: "cmd/bsq", Line: 1, Col: 1}, QueryOptions{Root: root, LookPath: hasGopls})
			return err
		},
		func() error {
			_, err := QueryHover(context.Background(), Target{File: "pkg.go", Line: 1, Col: 1}, QueryOptions{Root: root, LookPath: hasGopls})
			return err
		},
	} {
		err := fn()
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("expected directory error, got %v", err)
		}
	}

	// Python missing server message includes both ty and pyright-langserver.
	noBins := func(string) (string, error) { return "", errors.New("not found") }
	pyRes, err := QueryDefinition(context.Background(), Target{File: "app.py", Line: 1, Col: 1}, QueryOptions{Root: root, LookPath: noBins})
	if err != nil {
		t.Fatalf("unexpected error for missing python server: %v", err)
	}
	if !strings.Contains(pyRes.Message, "ty") || !strings.Contains(pyRes.Message, "pyright-langserver") {
		t.Fatalf("expected python hint to mention ty and pyright-langserver, got %q", pyRes.Message)
	}
}

func TestParseLocationsAndSymbolsEmptyNonNil(t *testing.T) {
	t.Parallel()
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage("[]")} {
		locs := parseLocations(raw, "")
		if locs == nil || len(locs) != 0 {
			t.Fatalf("expected non-nil empty NavLocation slice for %q, got %#v", string(raw), locs)
		}
		b, err := json.Marshal(NavResult{Command: "def", Available: true, Locations: locs})
		if err != nil || !strings.Contains(string(b), `"locations":[]`) {
			t.Fatalf("expected [] in JSON, got %s err=%v", string(b), err)
		}

		syms := parseSymbols(raw, "")
		if syms == nil || len(syms) != 0 {
			t.Fatalf("expected non-nil empty SymbolEntry slice for %q, got %#v", string(raw), syms)
		}
		sb, err := json.Marshal(SymbolResult{Command: "syms", Available: true, Symbols: syms})
		if err != nil || !strings.Contains(string(sb), `"symbols":[]`) {
			t.Fatalf("expected [] in JSON, got %s err=%v", string(sb), err)
		}
	}
}
