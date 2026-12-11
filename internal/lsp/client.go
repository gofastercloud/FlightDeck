package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// WriteMessage writes a Content-Length framed JSON-RPC 2.0 message to w.
func WriteMessage(w io.Writer, msg any) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal lsp message: %w", err)
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
	if _, err := io.WriteString(w, header); err != nil {
		return fmt.Errorf("write lsp header: %w", err)
	}
	if _, err := w.Write(payload); err != nil {
		return fmt.Errorf("write lsp body: %w", err)
	}
	return nil
}

// ReadMessage reads a single Content-Length framed JSON-RPC 2.0 payload from r.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
			name := strings.TrimSpace(trimmed[:colon])
			val := strings.TrimSpace(trimmed[colon+1:])
			if strings.EqualFold(name, "Content-Length") {
				n, convErr := strconv.Atoi(val)
				if convErr != nil || n < 0 {
					return nil, fmt.Errorf("invalid Content-Length %q", val)
				}
				contentLength = n
			}
		}
	}
	if contentLength < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("read lsp body (%d bytes): %w", contentLength, err)
	}
	return body, nil
}

type pendingCall struct {
	ch chan Response
}

type openedDoc struct {
	version int
	content string
}

// Client is a pure-stdlib JSON-RPC 2.0 LSP client.
type Client struct {
	root   string
	r      *bufio.Reader
	w      io.WriteCloser
	cmd    *exec.Cmd
	stderr bytes.Buffer

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendMu  sync.Mutex
	pending map[int64]pendingCall

	docsMu sync.Mutex
	docs   map[string]openedDoc

	closedOnce sync.Once
	done       chan struct{}
	readErr    error
}

// StartStdio spawns command in root and returns an uninitialised LSP Client.
func StartStdio(ctx context.Context, root string, command []string) (*Client, error) {
	if len(command) == 0 {
		return nil, errors.New("empty lsp server command")
	}
	cmd := exec.Command(command[0], command[1:]...)
	if root != "" {
		cmd.Dir = root
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("lsp stdout pipe: %w", err)
	}
	c := &Client{
		root:    root,
		r:       bufio.NewReaderSize(stdout, 64*1024),
		w:       stdin,
		cmd:     cmd,
		pending: make(map[int64]pendingCall),
		docs:    make(map[string]openedDoc),
		done:    make(chan struct{}),
	}
	cmd.Stderr = &c.stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start lsp server %q: %w", command[0], err)
	}
	go c.readLoop()
	return c, nil
}

// NewClient constructs an LSP Client over an existing reader and writer (e.g. io.Pipe for tests).
func NewClient(root string, r io.Reader, w io.WriteCloser) *Client {
	c := &Client{
		root:    root,
		r:       bufio.NewReaderSize(r, 64*1024),
		w:       w,
		pending: make(map[int64]pendingCall),
		docs:    make(map[string]openedDoc),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *Client) readLoop() {
	defer close(c.done)
	for {
		raw, err := ReadMessage(c.r)
		if err != nil {
			c.readErr = err
			c.failAllPending(err)
			return
		}
		var msg Response
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		// Server-initiated request (has both method and non-empty id): reply with null
		// so servers like gopls or typescript-language-server never block on config/progress.
		if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
			go c.replyNull(msg.ID)
			continue
		}
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			// Notification from server; ignore.
			continue
		}
		id, err := strconv.ParseInt(string(msg.ID), 10, 64)
		if err != nil {
			continue
		}
		c.pendMu.Lock()
		pc, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.pendMu.Unlock()
		if ok {
			pc.ch <- msg
		}
	}
}

func (c *Client) failAllPending(err error) {
	c.pendMu.Lock()
	pending := c.pending
	c.pending = make(map[int64]pendingCall)
	c.pendMu.Unlock()
	for _, pc := range pending {
		pc.ch <- Response{
			Error: &RPCError{Code: -32000, Message: err.Error()},
		}
	}
}

func (c *Client) replyNull(id json.RawMessage) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = WriteMessage(c.w, map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(id),
		"result":  nil,
	})
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	ch := make(chan Response, 1)

	c.pendMu.Lock()
	select {
	case <-c.done:
		c.pendMu.Unlock()
		return fmt.Errorf("lsp client closed (%v)", c.readErr)
	default:
		c.pending[id] = pendingCall{ch: ch}
	}
	c.pendMu.Unlock()

	req := Request{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	c.writeMu.Lock()
	err := WriteMessage(c.w, req)
	c.writeMu.Unlock()
	if err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return err
	}

	select {
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	}
}

func (c *Client) notify(method string, params any) error {
	notif := Notification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return WriteMessage(c.w, notif)
}

// Initialize performs the LSP initialize/initialized handshake for root.
func (c *Client) Initialize(ctx context.Context) error {
	rootURI := ""
	if c.root != "" {
		rootURI = FileToURI(c.root)
	}
	params := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   rootURI,
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"definition": map[string]any{"linkSupport": true},
				"references": map[string]any{},
				"hover":      map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
			},
			"workspace": map[string]any{
				"symbol": map[string]any{},
			},
		},
	}
	var initResult json.RawMessage
	if err := c.call(ctx, "initialize", params, &initResult); err != nil {
		return fmt.Errorf("lsp initialize: %w", err)
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("lsp initialized notification: %w", err)
	}
	return nil
}

// EnsureOpen reads filePath from disk (if content is empty) and sends
// textDocument/didOpen or textDocument/didChange when the document is new or modified.
func (c *Client) EnsureOpen(filePath, languageID, content string) (string, error) {
	absPath := filePath
	if !filepath.IsAbs(absPath) && c.root != "" {
		absPath = filepath.Join(c.root, absPath)
	}
	if abs, err := filepath.Abs(absPath); err == nil {
		absPath = abs
	}
	if content == "" {
		raw, err := os.ReadFile(absPath)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", filePath, err)
		}
		content = string(raw)
	}
	uri := FileToURI(absPath)

	c.docsMu.Lock()
	prev, opened := c.docs[uri]
	if !opened {
		c.docs[uri] = openedDoc{version: 1, content: content}
		c.docsMu.Unlock()
		err := c.notify("textDocument/didOpen", map[string]any{
			"textDocument": TextDocumentItem{
				URI:        uri,
				LanguageID: languageID,
				Version:    1,
				Text:       content,
			},
		})
		return uri, err
	}
	if prev.content == content {
		c.docsMu.Unlock()
		return uri, nil
	}
	nextVer := prev.version + 1
	c.docs[uri] = openedDoc{version: nextVer, content: content}
	c.docsMu.Unlock()

	err := c.notify("textDocument/didChange", map[string]any{
		"textDocument": map[string]any{
			"uri":     uri,
			"version": nextVer,
		},
		"contentChanges": []map[string]any{
			{"text": content},
		},
	})
	return uri, err
}

// Definition queries textDocument/definition for target (1-based line/col).
func (c *Client) Definition(ctx context.Context, spec ServerSpec, target Target) ([]NavLocation, error) {
	uri, err := c.EnsureOpen(target.File, spec.LanguageID(target.File), "")
	if err != nil {
		return nil, err
	}
	params := TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     target.ToLSPPosition(),
	}
	var raw json.RawMessage
	if err := c.call(ctx, "textDocument/definition", params, &raw); err != nil {
		return nil, err
	}
	return parseLocations(raw, c.root), nil
}

// References queries textDocument/references for target (1-based line/col).
func (c *Client) References(ctx context.Context, spec ServerSpec, target Target, includeDecl bool) ([]NavLocation, error) {
	uri, err := c.EnsureOpen(target.File, spec.LanguageID(target.File), "")
	if err != nil {
		return nil, err
	}
	params := ReferenceParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     target.ToLSPPosition(),
		Context:      ReferenceContext{IncludeDeclaration: includeDecl},
	}
	var raw json.RawMessage
	if err := c.call(ctx, "textDocument/references", params, &raw); err != nil {
		return nil, err
	}
	return parseLocations(raw, c.root), nil
}

// Hover queries textDocument/hover for target (1-based line/col).
func (c *Client) Hover(ctx context.Context, spec ServerSpec, target Target) (HoverResult, error) {
	uri, err := c.EnsureOpen(target.File, spec.LanguageID(target.File), "")
	if err != nil {
		return HoverResult{}, err
	}
	params := TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     target.ToLSPPosition(),
	}
	var h Hover
	if err := c.call(ctx, "textDocument/hover", params, &h); err != nil {
		return HoverResult{}, err
	}
	res := HoverResult{
		Command:   "hover",
		Available: true,
		Server:    spec.Name,
		File:      target.File,
		Line:      target.Line,
		Col:       target.Col,
		Contents:  extractHoverContents(h.Contents),
	}
	if h.Range != nil {
		loc := rangeToNavLocation(target.File, *h.Range)
		res.Range = &loc
	}
	return res, nil
}

// Symbols queries workspace/symbol for query.
func (c *Client) Symbols(ctx context.Context, spec ServerSpec, query string) ([]SymbolEntry, error) {
	params := map[string]any{"query": query}
	var raw json.RawMessage
	if err := c.call(ctx, "workspace/symbol", params, &raw); err != nil {
		return nil, err
	}
	return parseSymbols(raw, c.root), nil
}

// Close sends shutdown + exit, closes the transport, and terminates any spawned process.
func (c *Client) Close() error {
	var closeErr error
	c.closedOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.call(ctx, "shutdown", nil, nil)
		cancel()
		_ = c.notify("exit", nil)
		if c.w != nil {
			closeErr = c.w.Close()
		}
		if c.cmd != nil && c.cmd.Process != nil {
			waitCh := make(chan error, 1)
			go func() {
				waitCh <- c.cmd.Wait()
			}()
			select {
			case err := <-waitCh:
				if err != nil && closeErr == nil {
					closeErr = err
				}
			case <-time.After(1500 * time.Millisecond):
				_ = c.cmd.Process.Kill()
				<-waitCh
			}
		}
	})
	return closeErr
}

func parseLocations(raw json.RawMessage, root string) []NavLocation {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []NavLocation{}
	}
	if trimmed[0] == '{' {
		var loc Location
		if err := json.Unmarshal(trimmed, &loc); err == nil && loc.URI != "" {
			return []NavLocation{rangeToNavLocation(URIToFile(loc.URI, root), loc.Range)}
		}
		var link LocationLink
		if err := json.Unmarshal(trimmed, &link); err == nil && link.TargetURI != "" {
			r := link.TargetSelectionRange
			if r == (Range{}) {
				r = link.TargetRange
			}
			return []NavLocation{rangeToNavLocation(URIToFile(link.TargetURI, root), r)}
		}
		return []NavLocation{}
	}
	if trimmed[0] != '[' {
		return []NavLocation{}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return []NavLocation{}
	}
	out := make([]NavLocation, 0, len(items))
	for _, item := range items {
		var loc Location
		if err := json.Unmarshal(item, &loc); err == nil && loc.URI != "" {
			out = append(out, rangeToNavLocation(URIToFile(loc.URI, root), loc.Range))
			continue
		}
		var link LocationLink
		if err := json.Unmarshal(item, &link); err == nil && link.TargetURI != "" {
			r := link.TargetSelectionRange
			if r == (Range{}) {
				r = link.TargetRange
			}
			out = append(out, rangeToNavLocation(URIToFile(link.TargetURI, root), r))
		}
	}
	return out
}

func rangeToNavLocation(file string, r Range) NavLocation {
	return NavLocation{
		File:    file,
		Line:    r.Start.Line + 1,
		Col:     r.Start.Character + 1,
		EndLine: r.End.Line + 1,
		EndCol:  r.End.Character + 1,
	}
}

func parseSymbols(raw json.RawMessage, root string) []SymbolEntry {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' {
		return []SymbolEntry{}
	}
	var items []WorkspaceSymbol
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return []SymbolEntry{}
	}
	out := make([]SymbolEntry, 0, len(items))
	for _, item := range items {
		if item.Name == "" {
			continue
		}
		line, col := 1, 1
		if item.Location.Range != nil {
			line = item.Location.Range.Start.Line + 1
			col = item.Location.Range.Start.Character + 1
		}
		out = append(out, SymbolEntry{
			Name:      item.Name,
			Kind:      SymbolKindName(item.Kind),
			Container: item.ContainerName,
			File:      URIToFile(item.Location.URI, root),
			Line:      line,
			Col:       col,
		})
	}
	return out
}

func extractHoverContents(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	// Plain string
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		return strings.TrimSpace(s)
	}
	// MarkupContent or MarkedString object
	var obj struct {
		Kind     string `json:"kind"`
		Language string `json:"language"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(trimmed, &obj); err == nil && obj.Value != "" {
		return strings.TrimSpace(obj.Value)
	}
	// Array of MarkedString
	if trimmed[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err == nil {
			parts := make([]string, 0, len(arr))
			for _, elem := range arr {
				if part := extractHoverContents(elem); part != "" {
					parts = append(parts, part)
				}
			}
			return strings.TrimSpace(strings.Join(parts, "\n\n"))
		}
	}
	return ""
}
