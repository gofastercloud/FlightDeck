package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

func TestRunLSPCmdDefRefsHoverSymsStatus(t *testing.T) {
	deps := &lspCmdDeps{
		getwd: func() (string, error) { return "/tmp/repo", nil },
		queryDef: func(_ context.Context, tgt lsp.Target, opts lsp.QueryOptions) (lsp.NavResult, error) {
			return lsp.NavResult{
				Command:   "def",
				Available: true,
				Server:    "gopls",
				Locations: []lsp.NavLocation{{File: tgt.File, Line: 42, Col: 6}},
			}, nil
		},
		queryRef: func(_ context.Context, tgt lsp.Target, opts lsp.QueryOptions) (lsp.NavResult, error) {
			return lsp.NavResult{
				Command:   "refs",
				Available: true,
				Server:    "gopls",
				Locations: []lsp.NavLocation{
					{File: "a.go", Line: 10, Col: 2},
					{File: "b.go", Line: 20, Col: 4},
				},
			}, nil
		},
		queryHov: func(_ context.Context, tgt lsp.Target, opts lsp.QueryOptions) (lsp.HoverResult, error) {
			return lsp.HoverResult{
				Command:   "hover",
				Available: true,
				Server:    "gopls",
				File:      tgt.File,
				Line:      tgt.Line,
				Col:       tgt.Col,
				Contents:  "func Foo() error",
			}, nil
		},
		querySym: func(_ context.Context, q string, opts lsp.QueryOptions) (lsp.SymbolResult, error) {
			return lsp.SymbolResult{
				Command:   "syms",
				Available: true,
				Server:    "gopls",
				Query:     q,
				Symbols:   []lsp.SymbolEntry{{Name: "Foo", Kind: "func", Container: "main", File: "main.go", Line: 5, Col: 6}},
			}, nil
		},
		detect: func(root string) []lsp.ServerStatus {
			return []lsp.ServerStatus{{Name: "gopls", Languages: []string{"go"}, Installed: true, DaemonRunning: true}}
		},
	}

	// def text output with trailing --json=false / positional first
	var out, errBuf bytes.Buffer
	code := runLSPCmd([]string{"def", "main.go:10:5"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || strings.TrimSpace(out.String()) != "main.go:42:6" {
		t.Fatalf("def text: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// refs json output with trailing --json flag
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"refs", "main.go:10:5", "--json"}, &out, &errBuf, deps)
	if code != lsp.ExitOK {
		t.Fatalf("refs json: code=%d err=%q", code, errBuf.String())
	}
	var nav lsp.NavResult
	if err := json.Unmarshal(out.Bytes(), &nav); err != nil || len(nav.Locations) != 2 {
		t.Fatalf("refs json unmarshal: %v out=%q", err, out.String())
	}

	// hover text
	out.Reset()
	code = runLSPCmd([]string{"hover", "main.go:10:5"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "func Foo() error") {
		t.Fatalf("hover: code=%d out=%q", code, out.String())
	}

	// syms text
	out.Reset()
	code = runLSPCmd([]string{"syms", "Foo"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "func Foo (main)  main.go:5:6") {
		t.Fatalf("syms: code=%d out=%q", code, out.String())
	}

	// status text
	out.Reset()
	code = runLSPCmd([]string{"status"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "daemon-running") {
		t.Fatalf("status: code=%d out=%q", code, out.String())
	}
}

func TestRunLSPCmdExitCodesAndGracefulFallback(t *testing.T) {
	deps := &lspCmdDeps{
		getwd: func() (string, error) { return "/tmp/repo", nil },
		queryDef: func(_ context.Context, _ lsp.Target, _ lsp.QueryOptions) (lsp.NavResult, error) {
			return lsp.NavResult{
				Command:   "def",
				Available: false,
				Server:    "gopls",
				Message:   "language server \"gopls\" not installed (graceful fallback)",
			}, nil
		},
		querySym: func(_ context.Context, _ string, _ lsp.QueryOptions) (lsp.SymbolResult, error) {
			return lsp.SymbolResult{}, errors.New("boom")
		},
	}

	var out, errBuf bytes.Buffer
	// Missing server returns ExitOK (0) gracefully.
	code := runLSPCmd([]string{"def", "main.go:1:1"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "not installed") {
		t.Fatalf("expected ExitOK graceful fallback, got code=%d out=%q", code, out.String())
	}

	// Operational error returns ExitError (1).
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"syms", "Foo"}, &out, &errBuf, deps)
	if code != lsp.ExitError {
		t.Fatalf("expected ExitError (1), got %d", code)
	}

	// Malformed target returns ExitInvalid (2).
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"def", "badtarget"}, &out, &errBuf, deps)
	if code != lsp.ExitInvalid {
		t.Fatalf("expected ExitInvalid (2), got %d", code)
	}

	// Help returns ExitOK (0) and documents stop/--all.
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"--help"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "Exit Codes:") || !strings.Contains(out.String(), "stop") || !strings.Contains(out.String(), "--all") {
		t.Fatalf("expected ExitOK help with stop/--all, got code=%d out=%q", code, out.String())
	}
}

func TestRunLSPCmdJSONErrorsAndStop(t *testing.T) {
	errBoom := errors.New("lsp rpc error -32602: invalid params")
	deps := &lspCmdDeps{
		getwd: func() (string, error) { return "/tmp/repo", nil },
		queryDef: func(_ context.Context, _ lsp.Target, _ lsp.QueryOptions) (lsp.NavResult, error) {
			return lsp.NavResult{Command: "def", Available: true, Server: "gopls"}, errBoom
		},
		queryRef: func(_ context.Context, _ lsp.Target, _ lsp.QueryOptions) (lsp.NavResult, error) {
			return lsp.NavResult{Command: "refs", Available: true, Server: "gopls"}, errBoom
		},
		queryHov: func(_ context.Context, _ lsp.Target, _ lsp.QueryOptions) (lsp.HoverResult, error) {
			return lsp.HoverResult{Command: "hover", Available: true, Server: "gopls"}, errBoom
		},
		querySym: func(_ context.Context, _ string, _ lsp.QueryOptions) (lsp.SymbolResult, error) {
			return lsp.SymbolResult{Command: "syms", Available: true, Server: "gopls"}, errBoom
		},
		stop: func(_ context.Context, _ string, root string, all bool) (lsp.StopResult, error) {
			if all {
				return lsp.StopResult{Command: "stop", All: true, Stopped: []string{"/tmp/a.sock"}}, nil
			}
			return lsp.StopResult{Command: "stop", Root: root, Stopped: []string{}}, nil
		},
	}

	for _, args := range [][]string{
		{"def", "main.go:1:1", "--json"},
		{"refs", "main.go:1:1", "--json"},
		{"hover", "main.go:1:1", "--json"},
		{"syms", "Foo", "--json"},
	} {
		var out, errBuf bytes.Buffer
		code := runLSPCmd(args, &out, &errBuf, deps)
		if code != lsp.ExitError {
			t.Fatalf("%v: expected ExitError, got %d", args, code)
		}
		var payload map[string]any
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatalf("%v: invalid json %q: %v", args, out.String(), err)
		}
		if payload["command"] != args[0] || payload["server"] != "gopls" || payload["available"] != true || payload["error"] != errBoom.Error() {
			t.Fatalf("%v: unexpected json error payload: %#v", args, payload)
		}
	}

	// stop no-op text
	var out, errBuf bytes.Buffer
	code := runLSPCmd([]string{"stop"}, &out, &errBuf, deps)
	if code != lsp.ExitOK || !strings.Contains(out.String(), "no running lsp daemons") {
		t.Fatalf("stop text: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// stop --all --json
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"stop", "--all", "--json"}, &out, &errBuf, deps)
	if code != lsp.ExitOK {
		t.Fatalf("stop --all --json: code=%d err=%q", code, errBuf.String())
	}
	var stopRes lsp.StopResult
	if err := json.Unmarshal(out.Bytes(), &stopRes); err != nil || !stopRes.All || len(stopRes.Stopped) != 1 {
		t.Fatalf("stop --all --json decode: %v out=%q", err, out.String())
	}

	// stop error with --json
	deps.stop = func(context.Context, string, string, bool) (lsp.StopResult, error) {
		return lsp.StopResult{Command: "stop"}, errors.New("shutdown failed")
	}
	out.Reset()
	errBuf.Reset()
	code = runLSPCmd([]string{"stop", "--json"}, &out, &errBuf, deps)
	if code != lsp.ExitError || !strings.Contains(out.String(), `"error":"shutdown failed"`) {
		t.Fatalf("stop error --json: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
