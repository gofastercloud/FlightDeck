// Package lsp provides a pure-stdlib JSON-RPC 2.0 Language Server Protocol
// client, server auto-detection, optional per-worktree Unix socket daemon, and
// usage telemetry for BorderSquirrel agents.
package lsp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// Exit codes for the `bsq lsp` CLI surface.
const (
	ExitOK      = 0
	ExitError   = 1
	ExitInvalid = 2
)

// JSON-RPC 2.0 wire types.

// Request represents an outbound JSON-RPC 2.0 request.
type Request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// Notification represents an outbound JSON-RPC 2.0 notification (no ID).
type Notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// Response represents an inbound JSON-RPC 2.0 message.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("lsp rpc error %d: %s", e.Code, e.Message)
}

// LSP 3.x protocol structures.

// Position is a 0-based line and UTF-16 character offset in a document.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is a half-open [Start, End) span in a document.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location represents a location inside a resource, such as a line inside a text file.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// LocationLink represents a link between a source and a target location.
type LocationLink struct {
	TargetURI            string `json:"targetUri"`
	TargetRange          Range  `json:"targetRange"`
	TargetSelectionRange Range  `json:"targetSelectionRange"`
}

// TextDocumentIdentifier identifies a text document using a URI.
type TextDocumentIdentifier struct {
	URI string `json:"uri"`
}

// TextDocumentItem transfers a text document from client to server.
type TextDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

// TextDocumentPositionParams is a parameter literal used in requests to pass a text document and a position inside it.
type TextDocumentPositionParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
}

// ReferenceContext configures textDocument/references behaviour.
type ReferenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

// ReferenceParams is sent for textDocument/references.
type ReferenceParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
	Context      ReferenceContext       `json:"context"`
}

// SymbolInformation represents information about programming constructs like variables, classes, interfaces etc.
type SymbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      Location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// WorkspaceSymbol represents a symbol returned by workspace/symbol (LSP 3.17).
type WorkspaceSymbol struct {
	Name          string `json:"name"`
	Kind          int    `json:"kind"`
	ContainerName string `json:"containerName,omitempty"`
	Location      struct {
		URI   string `json:"uri"`
		Range *Range `json:"range,omitempty"`
	} `json:"location"`
}

// Hover is the result of a textDocument/hover request.
type Hover struct {
	Contents json.RawMessage `json:"contents"`
	Range    *Range          `json:"range,omitempty"`
}

// CLI / Agent compact output types.

// Target represents a parsed 1-based <file>:<line>:<col> CLI target.
type Target struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

// ParseTarget parses a `<file>:<line>:<col>` specification with 1-based line and column.
func ParseTarget(spec string) (Target, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return Target{}, fmt.Errorf("empty target: expected <file>:<line>:<col>")
	}
	lastColon := strings.LastIndex(spec, ":")
	if lastColon < 0 {
		return Target{}, fmt.Errorf("invalid target %q: expected <file>:<line>:<col>", spec)
	}
	colStr := spec[lastColon+1:]
	rest := spec[:lastColon]
	prevColon := strings.LastIndex(rest, ":")
	if prevColon < 0 {
		return Target{}, fmt.Errorf("invalid target %q: expected <file>:<line>:<col>", spec)
	}
	lineStr := rest[prevColon+1:]
	file := rest[:prevColon]
	if strings.TrimSpace(file) == "" {
		return Target{}, fmt.Errorf("invalid target %q: empty file path", spec)
	}
	line, err := strconv.Atoi(lineStr)
	if err != nil || line < 1 {
		return Target{}, fmt.Errorf("invalid line %q in target %q: must be >= 1", lineStr, spec)
	}
	col, err := strconv.Atoi(colStr)
	if err != nil || col < 1 {
		return Target{}, fmt.Errorf("invalid column %q in target %q: must be >= 1", colStr, spec)
	}
	return Target{
		File: file,
		Line: line,
		Col:  col,
	}, nil
}

// ToLSPPosition converts a 1-based CLI Target to a 0-based LSP Position.
func (t Target) ToLSPPosition() Position {
	line := t.Line - 1
	if line < 0 {
		line = 0
	}
	col := t.Col - 1
	if col < 0 {
		col = 0
	}
	return Position{Line: line, Character: col}
}

// NavLocation is a compact 1-based source location for LLM consumption.
type NavLocation struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	EndLine int    `json:"end_line,omitempty"`
	EndCol  int    `json:"end_col,omitempty"`
}

// String formats NavLocation as `file:line:col`.
func (l NavLocation) String() string {
	return fmt.Sprintf("%s:%d:%d", l.File, l.Line, l.Col)
}

// NavResult is the structured result for `def` and `refs`.
type NavResult struct {
	Command   string        `json:"command"`
	Available bool          `json:"available"`
	Server    string        `json:"server,omitempty"`
	Locations []NavLocation `json:"locations"`
	Message   string        `json:"message,omitempty"`
}

// SymbolEntry is a compact workspace symbol entry.
type SymbolEntry struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Container string `json:"container,omitempty"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Col       int    `json:"col"`
}

// SymbolResult is the structured result for `syms`.
type SymbolResult struct {
	Command   string        `json:"command"`
	Available bool          `json:"available"`
	Server    string        `json:"server,omitempty"`
	Query     string        `json:"query"`
	Symbols   []SymbolEntry `json:"symbols"`
	Message   string        `json:"message,omitempty"`
}

// HoverResult is the structured result for `hover`.
type HoverResult struct {
	Command   string       `json:"command"`
	Available bool         `json:"available"`
	Server    string       `json:"server,omitempty"`
	File      string       `json:"file"`
	Line      int          `json:"line"`
	Col       int          `json:"col"`
	Contents  string       `json:"contents"`
	Range     *NavLocation `json:"range,omitempty"`
	Message   string       `json:"message,omitempty"`
}

// ServerStatus describes an installed or missing language server and its daemon state.
type ServerStatus struct {
	Name          string   `json:"name"`
	Languages     []string `json:"languages"`
	Binary        string   `json:"binary,omitempty"`
	Command       []string `json:"command"`
	Installed     bool     `json:"installed"`
	SocketPath    string   `json:"socket_path,omitempty"`
	DaemonRunning bool     `json:"daemon_running"`
}

// StatusResult is the structured result for `bsq lsp status`.
type StatusResult struct {
	Root    string         `json:"root"`
	Servers []ServerStatus `json:"servers"`
}

// StopResult is the structured result for `bsq lsp stop`.
type StopResult struct {
	Command string   `json:"command"`
	Root    string   `json:"root,omitempty"`
	All     bool     `json:"all,omitempty"`
	Stopped []string `json:"stopped"`
}

// FileToURI converts a filesystem path to a canonical `file://` URI.
func FileToURI(path string) string {
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{
		Scheme: "file",
		Path:   slashed,
	}
	return u.String()
}

// URIToFile converts a `file://` URI to a filesystem path, returning a path
// relative to root when the file resides inside root.
func URIToFile(rawURI, root string) string {
	if rawURI == "" {
		return ""
	}
	u, err := url.Parse(rawURI)
	if err != nil || u.Scheme != "file" {
		return rawURI
	}
	p := filepath.FromSlash(u.Path)
	if root != "" {
		absRoot, rErr := filepath.Abs(root)
		absPath, pErr := filepath.Abs(p)
		if rErr == nil && pErr == nil {
			if rel, relErr := filepath.Rel(absRoot, absPath); relErr == nil && !strings.HasPrefix(rel, "..") {
				return filepath.ToSlash(rel)
			}
		}
	}
	return p
}

var symbolKindNames = [...]string{
	1: "file", 2: "module", 3: "namespace", 4: "package", 5: "class",
	6: "method", 7: "property", 8: "field", 9: "constructor", 10: "enum",
	11: "interface", 12: "func", 13: "var", 14: "const", 15: "string",
	16: "number", 17: "boolean", 18: "array", 19: "object", 20: "key",
	21: "null", 22: "enum-member", 23: "struct", 24: "event", 25: "operator",
	26: "type-param",
}

// SymbolKindName maps an LSP SymbolKind integer to a compact human-readable label.
func SymbolKindName(kind int) string {
	if kind >= 1 && kind < len(symbolKindNames) {
		return symbolKindNames[kind]
	}
	return "symbol"
}
