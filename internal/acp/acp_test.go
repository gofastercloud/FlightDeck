package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
)

type mockForwarder struct {
	mu       sync.Mutex
	requests []ApprovalRequest
	decision ApprovalDecision
	err      error
}

func (m *mockForwarder) RequestApproval(_ context.Context, req ApprovalRequest) (ApprovalDecision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, req)
	return m.decision, m.err
}

func (m *mockForwarder) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func TestACPClientLifecycleStreamingAndLargePayload(t *testing.T) {
	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	defer clientR.Close()
	defer serverW.Close()
	defer serverR.Close()
	defer clientW.Close()

	var (
		mu             sync.Mutex
		updates        []SessionUpdate
		seenMCPServers string
	)

	// Start mock ACP server in-process over io.Pipe.
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		br := bufio.NewReaderSize(serverR, 256*1024)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req rpcMessage
			if err := json.Unmarshal(line, &req); err != nil {
				continue
			}
			switch req.Method {
			case "initialize":
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "mock-opencode", "version": "1.0"},
						"authMethods":     []any{},
					},
				})
				_, _ = serverW.Write(append(resp, '\n'))

			case "session/new":
				var rawParams map[string]json.RawMessage
				_ = json.Unmarshal(req.Params, &rawParams)
				mu.Lock()
				seenMCPServers = strings.TrimSpace(string(rawParams["mcpServers"]))
				mu.Unlock()

				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result": map[string]any{
						"sessionId": "sess-acp-1",
					},
				})
				_, _ = serverW.Write(append(resp, '\n'))

			case "session/prompt":
				// Stream a thought chunk + large (>64 KB) agent message chunk + unknown extra field.
				largeText := strings.Repeat("A", 96*1024)
				n1, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-acp-1",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "thinking..."},
							"extraUnknown":  map[string]any{"nested": true},
						},
					},
				})
				_, _ = serverW.Write(append(n1, '\n'))

				n2, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-acp-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": largeText},
							"usage": map[string]any{
								"inputTokens":  120,
								"outputTokens": 450,
								"cachedTokens": 30,
							},
						},
					},
				})
				_, _ = serverW.Write(append(n2, '\n'))

				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result": map[string]any{
						"stopReason": "end_turn",
						"usage": map[string]any{
							"inputTokens":  120,
							"outputTokens": 450,
							"cachedTokens": 30,
							"totalTokens":  570,
						},
					},
				})
				_, _ = serverW.Write(append(resp, '\n'))
			}
		}
	}()

	client := NewClientFromStreams(clientR, clientW, ClientOptions{
		OnUpdate: func(u SessionUpdate) {
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
		},
	})
	defer func() {
		_ = client.Close()
		<-serverDone
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := client.Initialize(ctx, InitializeParams{})
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if initRes.ProtocolVersion != 1 {
		t.Fatalf("ProtocolVersion = %d, want 1", initRes.ProtocolVersion)
	}

	// Empty authMethods should succeed without calling authenticate RPC.
	authRes, err := client.Authenticate(ctx, AuthenticateParams{})
	if err != nil || !authRes.Authenticated {
		t.Fatalf("Authenticate failed: res=%+v err=%v", authRes, err)
	}

	sessRes, err := client.NewSession(ctx, NewSessionParams{Cwd: "/tmp/wt"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if sessRes.SessionID != "sess-acp-1" {
		t.Fatalf("SessionID = %q, want sess-acp-1", sessRes.SessionID)
	}
	mu.Lock()
	mcpJSON := seenMCPServers
	mu.Unlock()
	if mcpJSON != "[]" {
		t.Fatalf("mcpServers marshalled as %q, want \"[]\"", mcpJSON)
	}

	promptRes, err := client.Prompt(ctx, PromptParams{
		SessionID: sessRes.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "hello"}},
	})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if promptRes.StopReason != "end_turn" {
		t.Fatalf("StopReason = %q, want end_turn", promptRes.StopReason)
	}
	if promptRes.Usage == nil || promptRes.Usage.OutputTokens != 450 {
		t.Fatalf("Usage = %+v, want OutputTokens=450", promptRes.Usage)
	}

	mu.Lock()
	gotUpdates := append([]SessionUpdate(nil), updates...)
	mu.Unlock()
	if len(gotUpdates) != 2 {
		t.Fatalf("got %d updates, want 2", len(gotUpdates))
	}
	if gotUpdates[1].Content == nil || len(gotUpdates[1].Content.Text) != 96*1024 {
		t.Fatalf("large update text length = %d, want %d", len(gotUpdates[1].Content.Text), 96*1024)
	}
}

func TestACPPermissionBridgeWithWorktreeGrant(t *testing.T) {
	worktree := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	grant := &flightdeck.WorktreeGrant{
		Version:      flightdeck.WorktreeGrantVersion,
		Role:         flightdeck.RoleBuilder,
		WorktreeRoot: worktree,
		AllowedGlobs: []string{"internal/acp/**"},
		DeniedGlobs:  []string{"internal/web/**"},
	}

	forwarder := &mockForwarder{
		decision: ApprovalDecision{Approved: true},
	}

	handler := NewGrantPolicyPermissionHandler(PolicyBridgeConfig{
		Role:      "builder",
		Grant:     grant,
		Cwd:       worktree,
		Session:   "FD-FlightDeck",
		Forwarder: forwarder,
	})

	clientR, serverW := io.Pipe()
	serverR, clientW := io.Pipe()
	defer clientR.Close()
	defer serverW.Close()
	defer serverR.Close()
	defer clientW.Close()

	var (
		mu        sync.Mutex
		outcomes  []PermissionResponse
	)

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		br := bufio.NewReader(serverR)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var msg rpcMessage
			if err := json.Unmarshal(line, &msg); err != nil {
				continue
			}
			if msg.Method == "session/prompt" {
				// 1. Out-of-scope write (internal/web/server.go) -> must auto-deny without calling forwarder.
				p1, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-1",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-1",
							"title":      "Write internal/web/server.go",
							"kind":       "edit",
							"locations":  []map[string]any{{"path": worktree + "/internal/web/server.go"}},
						},
						"options": []map[string]any{
							{"optionId": "allow-1", "kind": "allow_once"},
							{"optionId": "deny-1", "kind": "reject_once"},
						},
					},
				})
				_, _ = serverW.Write(append(p1, '\n'))

				// Read perm-1 response.
				r1Line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				var r1 rpcMessage
				_ = json.Unmarshal(r1Line, &r1)
				var pr1 PermissionResponse
				_ = json.Unmarshal(r1.Result, &pr1)
				mu.Lock()
				outcomes = append(outcomes, pr1)
				mu.Unlock()

				// 2. In-scope write (internal/acp/client.go) -> must call forwarder and allow.
				p2, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-2",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-1",
						"toolCall": map[string]any{
							"toolCallId": "tc-2",
							"title":      "Write internal/acp/client.go",
							"kind":       "edit",
							"locations":  []map[string]any{{"path": worktree + "/internal/acp/client.go"}},
						},
						"options": []map[string]any{
							{"optionId": "allow-2", "kind": "allow_once"},
							{"optionId": "deny-2", "kind": "reject_once"},
						},
					},
				})
				_, _ = serverW.Write(append(p2, '\n'))

				r2Line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				var r2 rpcMessage
				_ = json.Unmarshal(r2Line, &r2)
				var pr2 PermissionResponse
				_ = json.Unmarshal(r2.Result, &pr2)
				mu.Lock()
				outcomes = append(outcomes, pr2)
				mu.Unlock()

				// Complete prompt.
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"result":  map[string]any{"stopReason": "end_turn"},
				})
				_, _ = serverW.Write(append(resp, '\n'))
			}
		}
	}()

	client := NewClientFromStreams(clientR, clientW, ClientOptions{
		OnPermission: handler,
	})
	defer func() {
		_ = client.Close()
		<-serverDone
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := client.Prompt(ctx, PromptParams{
		SessionID: "sess-1",
		Prompt:    []ContentBlock{{Type: "text", Text: "edit files"}},
	})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if res.StopReason != "end_turn" {
		t.Fatalf("StopReason = %q, want end_turn", res.StopReason)
	}

	mu.Lock()
	got := append([]PermissionResponse(nil), outcomes...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("got %d permission outcomes, want 2", len(got))
	}
	if got[0].Outcome.OptionID != "deny-1" {
		t.Fatalf("out-of-scope outcome = %+v, want optionId=deny-1", got[0].Outcome)
	}
	if got[1].Outcome.OptionID != "allow-2" {
		t.Fatalf("in-scope outcome = %+v, want optionId=allow-2", got[1].Outcome)
	}
	if forwarder.count() != 1 {
		t.Fatalf("forwarder called %d times, want 1 (only for in-scope write)", forwarder.count())
	}
	if forwarder.requests[0].Session != "FD-FlightDeck" || forwarder.requests[0].Kind != "permission" {
		t.Fatalf("unexpected forwarder request: %+v", forwarder.requests[0])
	}
}

func TestACPSubprocessEnvInjectionAndClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	secretValue := "super-secret-gemini-key-test"
	client, err := NewClient(ctx, Config{
		Workdir: t.TempDir(),
		Argv:    []string{os.Args[0], "-test.run=TestHelperACPServer", "--"},
		Env:     []string{"GO_WANT_HELPER_ACP=1", "GEMINI_API_KEY=" + secretValue},
	})
	if err != nil {
		t.Fatalf("NewClient subprocess failed: %v", err)
	}

	initRes, err := client.Initialize(ctx, InitializeParams{})
	if err != nil {
		_ = client.Close()
		t.Fatalf("Initialize subprocess failed: %v", err)
	}
	if initRes.ProtocolVersion != 1 {
		_ = client.Close()
		t.Fatalf("ProtocolVersion = %d, want 1", initRes.ProtocolVersion)
	}

	// Verify context cancellation aborts an in-flight call cleanly.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	_, err = client.Prompt(shortCtx, PromptParams{
		SessionID: "hang",
		Prompt:    []ContentBlock{{Type: "text", Text: "hang"}},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		_ = client.Close()
		t.Fatalf("expected DeadlineExceeded on cancelled prompt, got %v", err)
	}

	if err := client.Close(); err != nil {
		// Wait/SIGTERM exit status is expected if subprocess was killed on Close.
		t.Logf("Close returned: %v", err)
	}
	if strings.Contains(client.StderrTail(), secretValue) {
		t.Fatal("secret value leaked into StderrTail")
	}
}

// TestHelperACPServer is invoked as a subprocess by TestACPSubprocessEnvInjectionAndClose.
func TestHelperACPServer(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_ACP") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "helper-acp-ready")
	br := bufio.NewReader(os.Stdin)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var req rpcMessage
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "helper-acp"},
				},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/prompt":
			// Intentionally block until stdin closes / SIGTERM so cancellation is tested.
			time.Sleep(5 * time.Second)
		}
	}
}

func TestACPAuthenticateSkipAndExplicitMethodAndPromptTextAndSetModel(t *testing.T) {
	t.Parallel()

	clientInR, clientInW := io.Pipe()
	serverOutR, serverOutW := io.Pipe()

	var mu sync.Mutex
	var methods []string
	var authMethodID string
	var setModelParams SetModelParams

	go func() {
		defer serverOutW.Close()
		br := bufio.NewReader(clientInR)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req rpcMessage
			if err := json.Unmarshal(line, &req); err != nil {
				continue
			}
			mu.Lock()
			methods = append(methods, req.Method)
			mu.Unlock()

			switch req.Method {
			case "initialize":
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result": map[string]any{
						"protocolVersion": 1,
						"authMethods": []map[string]any{
							{"id": "opencode-login", "name": "OpenCode Login"},
						},
					},
				})
				_, _ = fmt.Fprintln(serverOutW, string(resp))
			case "authenticate":
				var p AuthenticateParams
				_ = json.Unmarshal(req.Params, &p)
				mu.Lock()
				authMethodID = p.MethodID
				mu.Unlock()
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result":  map[string]any{"authenticated": true},
				})
				_, _ = fmt.Fprintln(serverOutW, string(resp))
			case "session/new":
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result":  map[string]any{"sessionId": "sess-opencode"},
				})
				_, _ = fmt.Fprintln(serverOutW, string(resp))
			case "session/set_model":
				var p SetModelParams
				_ = json.Unmarshal(req.Params, &p)
				mu.Lock()
				setModelParams = p
				mu.Unlock()
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"error":   map[string]any{"code": -32601, "message": "method not found"},
				})
				_, _ = fmt.Fprintln(serverOutW, string(resp))
			case "session/prompt":
				for _, chunk := range []string{"STAGE_", "A_OK"} {
					upd, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "sess-opencode",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": chunk},
							},
						},
					})
					_, _ = fmt.Fprintln(serverOutW, string(upd))
				}
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result":  map[string]any{"stopReason": "end_turn"},
				})
				_, _ = fmt.Fprintln(serverOutW, string(resp))
			}
		}
	}()

	var streamed strings.Builder
	client := NewClientFromStreams(serverOutR, clientInW, ClientOptions{
		OnUpdate: func(u SessionUpdate) {
			if u.SessionUpdate == "agent_message_chunk" && u.Content != nil {
				streamed.WriteString(u.Content.Text)
			}
		},
	})
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := client.Initialize(ctx, InitializeParams{})
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if len(initRes.AuthMethods) != 1 || initRes.AuthMethods[0].ID != "opencode-login" {
		t.Fatalf("unexpected AuthMethods: %+v", initRes.AuthMethods)
	}

	// Empty MethodID must skip authenticate RPC even when server advertised authMethods.
	authRes, err := client.Authenticate(ctx, AuthenticateParams{})
	if err != nil || !authRes.Authenticated {
		t.Fatalf("Authenticate with empty MethodID failed: res=%+v err=%v", authRes, err)
	}
	mu.Lock()
	for _, m := range methods {
		if m == "authenticate" {
			mu.Unlock()
			t.Fatalf("Authenticate with empty MethodID must not send authenticate RPC")
		}
	}
	mu.Unlock()

	// Explicit MethodID must send authenticate RPC with methodId.
	authRes, err = client.Authenticate(ctx, AuthenticateParams{MethodID: "opencode-login"})
	if err != nil || !authRes.Authenticated {
		t.Fatalf("Authenticate with explicit MethodID failed: res=%+v err=%v", authRes, err)
	}
	mu.Lock()
	gotAuthMethod := authMethodID
	mu.Unlock()
	if gotAuthMethod != "opencode-login" {
		t.Fatalf("authenticate methodId = %q, want opencode-login", gotAuthMethod)
	}

	sessRes, err := client.NewSession(ctx, NewSessionParams{Cwd: "/tmp/wt"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}

	// SetModel must send session/set_model and ignore -32601 gracefully.
	if err := client.SetModel(ctx, sessRes.SessionID, "gemini-2.5-pro"); err != nil {
		t.Fatalf("SetModel should ignore -32601, got: %v", err)
	}
	mu.Lock()
	gotSetModel := setModelParams
	mu.Unlock()
	if gotSetModel.SessionID != "sess-opencode" || gotSetModel.ModelID != "gemini-2.5-pro" {
		t.Fatalf("unexpected SetModel params: %+v", gotSetModel)
	}

	promptRes, err := client.Prompt(ctx, PromptParams{
		SessionID: sessRes.SessionID,
		Prompt:    []ContentBlock{{Type: "text", Text: "ping"}},
	})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if promptRes.Text != "STAGE_A_OK" {
		t.Fatalf("PromptResult.Text = %q, want STAGE_A_OK", promptRes.Text)
	}
	if streamed.String() != "STAGE_A_OK" {
		t.Fatalf("streamed OnUpdate text = %q, want STAGE_A_OK", streamed.String())
	}
}
