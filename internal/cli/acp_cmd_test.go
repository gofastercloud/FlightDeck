package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/runtime"
)

type mockHeadlessDriver struct {
	ensuredSession string
	spawnedSpecs   []runtime.BlockSpec
	closedBlocks   []string
}

func (m *mockHeadlessDriver) Name() string { return runtime.RuntimeHeadless }

func (m *mockHeadlessDriver) EnsureSession(_ context.Context, name, _ string) error {
	m.ensuredSession = name
	return nil
}

func (m *mockHeadlessDriver) SpawnBlock(_ context.Context, spec runtime.BlockSpec) (string, error) {
	m.spawnedSpecs = append(m.spawnedSpecs, spec)
	return "blk-headless-1", nil
}

func (m *mockHeadlessDriver) CloseBlock(_ context.Context, _, blockID string) error {
	m.closedBlocks = append(m.closedBlocks, blockID)
	return nil
}

func (m *mockHeadlessDriver) ListBlocks(_ context.Context, _ string) ([]runtime.BlockStatus, error) {
	return nil, nil
}

func (m *mockHeadlessDriver) SendInput(_ context.Context, _, _ string, _ []byte) error {
	return nil
}

func (m *mockHeadlessDriver) CaptureTail(_ context.Context, _, _ string, _ int) (string, error) {
	return "", nil
}

func (m *mockHeadlessDriver) TransferFile(_ context.Context, _, _ string) error {
	return nil
}

func TestLoadSecretEnvPermissionsAndParsing(t *testing.T) {
	dir := t.TempDir()
	badPath := filepath.Join(dir, "bad.env")
	if err := os.WriteFile(badPath, []byte("GEMINI_API_KEY=secret\n"), 0o644); err != nil {
		t.Fatalf("write bad.env: %v", err)
	}
	if _, err := flightdeck.LoadSecretEnv(badPath); err == nil || !strings.Contains(err.Error(), "insecure permissions") {
		t.Fatalf("expected insecure permissions error, got: %v", err)
	}

	goodPath := filepath.Join(dir, "good.env")
	content := "# secret env\nGEMINI_API_KEY=\"sk-test-123\"\nexport CUSTOM_VAR='hello'\n"
	if err := os.WriteFile(goodPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write good.env: %v", err)
	}
	bundle, err := flightdeck.LoadSecretEnv(goodPath)
	if err != nil {
		t.Fatalf("LoadSecretEnv failed: %v", err)
	}
	defer bundle.Scrub()
	pairs := bundle.ApplyToEnv(nil)
	if len(pairs) != 2 || pairs[0] != "CUSTOM_VAR=hello" || pairs[1] != "GEMINI_API_KEY=sk-test-123" {
		t.Fatalf("unexpected pairs: %v", pairs)
	}
}

func TestInjectGeminiEnvAlias(t *testing.T) {
	secret := "sk-gemini-alias-secret"
	env := injectGeminiEnvAlias([]string{"GEMINI_API_KEY=" + secret}, func(string) string { return "" })
	if len(env) != 2 || env[1] != "GOOGLE_GENERATIVE_AI_API_KEY="+secret {
		t.Fatalf("expected GOOGLE_GENERATIVE_AI_API_KEY alias, got %v", env)
	}

	// Do not overwrite an explicit GOOGLE_GENERATIVE_AI_API_KEY.
	explicit := []string{"GEMINI_API_KEY=" + secret, "GOOGLE_GENERATIVE_AI_API_KEY=explicit-val"}
	gotExplicit := injectGeminiEnvAlias(explicit, func(string) string { return "" })
	if len(gotExplicit) != 2 || gotExplicit[1] != "GOOGLE_GENERATIVE_AI_API_KEY=explicit-val" {
		t.Fatalf("expected explicit GOOGLE_GENERATIVE_AI_API_KEY preserved, got %v", gotExplicit)
	}
}

func TestRunHeadlessACP_EndToEndAndNoSecretLeak(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "acp.env")
	secret := "sk-headless-secret-xyz"
	if err := os.WriteFile(envPath, []byte("GEMINI_API_KEY="+secret+"\n"), 0o600); err != nil {
		t.Fatalf("write acp.env: %v", err)
	}

	mockDrv := &mockHeadlessDriver{}
	var stdout, stderr bytes.Buffer

	code := runHeadlessACP(context.Background(), headlessACPOptions{
		Session:        "FD-TestHeadless",
		Workdir:        dir,
		Model:          "gemini-2.5-pro",
		Prompt:         "say ok",
		EnvFile:        envPath,
		UseHeadlessPTY: true,
		ACPArgv:        []string{os.Args[0], "-test.run=TestHelperCLIACPServer", "--"},
		Getenv: func(k string) string {
			if k == "GO_WANT_HELPER_CLI_ACP" {
				return "1"
			}
			return ""
		},
		NewRuntimeDriver: func(opts runtime.DriverOptions) (runtime.Driver, error) {
			if opts.Runtime != runtime.RuntimeHeadless {
				t.Fatalf("Runtime = %q, want %q", opts.Runtime, runtime.RuntimeHeadless)
			}
			return mockDrv, nil
		},
	}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("runHeadlessACP exit = %d, stderr:\n%s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "ACP_OK" {
		t.Fatalf("stdout = %q, want ACP_OK", stdout.String())
	}
	if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
		t.Fatal("secret leaked into stdout or stderr")
	}
	if mockDrv.ensuredSession != "FD-TestHeadless" {
		t.Fatalf("ensuredSession = %q, want FD-TestHeadless", mockDrv.ensuredSession)
	}
	if len(mockDrv.spawnedSpecs) != 1 || len(mockDrv.closedBlocks) != 1 {
		t.Fatalf("expected 1 spawned and 1 closed headless PTY block, got spawned=%d closed=%d", len(mockDrv.spawnedSpecs), len(mockDrv.closedBlocks))
	}
}

func TestMainUpHeadlessACPRequiresPrompt(t *testing.T) {
	code := Main([]string{"bsq", "up", "--runtime", "headless", "--backend", "acp"}, "0.7.5")
	if code != 2 {
		t.Fatalf("Main(up --runtime headless --backend acp without --prompt) = %d, want 2", code)
	}
}

// TestHelperCLIACPServer is invoked as a subprocess by TestRunHeadlessACP_EndToEndAndNoSecretLeak.
func TestHelperCLIACPServer(t *testing.T) {
	if os.Getenv("GEMINI_API_KEY") != "sk-headless-secret-xyz" {
		return
	}
	if os.Getenv("GOOGLE_GENERATIVE_AI_API_KEY") != "sk-headless-secret-xyz" {
		return
	}
	br := bufio.NewReader(os.Stdin)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"authMethods": []map[string]any{
						{"id": "opencode-login", "name": "OpenCode Login"},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "authenticate":
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32602, "message": "Invalid params"},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/new":
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"sessionId": "cli-sess-1"},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/set_model":
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/prompt":
			upd, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "cli-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "ACP_OK"},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(upd))

			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		}
	}
}

func TestRunHeadlessACP_AgyProtocolAndLedgerUsage(t *testing.T) {
	workdir := t.TempDir()
	secret := "sk-agy-headless-test"
	envPath := filepath.Join(t.TempDir(), "gemini.env")
	if err := os.WriteFile(envPath, []byte("GEMINI_API_KEY="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runHeadlessACP(context.Background(), headlessACPOptions{
		Session:      "FD-agy-test",
		Workdir:      workdir,
		Model:        "gemini-4-hydrogen-medium",
		ThoughtLevel: "high",
		Prompt:       "hello agy",
		EnvFile:      envPath,
		ACPArgv:      []string{os.Args[0], "-test.run=TestHelperAgyACPServer"},
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runHeadlessACP = %d, stderr:\n%s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "AGY_ACP_OK" {
		t.Fatalf("stdout = %q, want AGY_ACP_OK", stdout.String())
	}
	if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
		t.Fatal("secret leaked in stdout or stderr")
	}

	// Verify EventTurnCompleted with UsageAttribution was written to <workdir>/.bsq/ledger.jsonl.
	store, _, err := ledger.Open(ledger.Options{Dir: filepath.Join(workdir, ".bsq")})
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	defer store.Close()

	tailRes, err := store.Tail(0, 10)
	if err != nil {
		t.Fatalf("store.Tail: %v", err)
	}
	if len(tailRes.Events) != 1 {
		t.Fatalf("expected 1 ledger event, got %d", len(tailRes.Events))
	}
	ev := tailRes.Events[0]
	if ev.Type != ledger.EventTurnCompleted || ev.Usage == nil {
		t.Fatalf("unexpected ledger event: %+v", ev)
	}
	if ev.Usage.Backend != "acp" || ev.Usage.Provider != "google-ai" || ev.Usage.CredentialMode != "byok" {
		t.Fatalf("unexpected UsageAttribution metadata: %+v", ev.Usage)
	}
	if ev.Usage.InputTokens != 1000 || ev.Usage.CachedTokens != 250 || ev.Usage.OutputTokens != 200 {
		t.Fatalf("unexpected token counts: %+v", ev.Usage)
	}
}

func TestResolveHeadlessACPGrantRole(t *testing.T) {
	root := t.TempDir()
	key := []byte("0123456789abcdef0123456789abcdef")
	grant, err := flightdeck.SignWorktreeGrant(flightdeck.WorktreeGrant{
		Version:      1,
		RunID:        "run-cli",
		Session:      "FD-cli",
		Role:         "builder",
		TaskID:       "t-cli",
		AgentID:      "b-cli",
		WorktreeRoot: root,
		AllowedGlobs: []string{"internal/cli/**"},
		IssuedAt:     time.Now().UTC().Add(-time.Minute).Format(time.RFC3339),
		ExpiresAt:    time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	grantPath := filepath.Join(t.TempDir(), "custom-grant.json")
	raw, _ := json.Marshal(grant)
	if err := os.WriteFile(grantPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	res := resolveHeadlessACPGrantRole(grantPath, root, func(string) string { return "" }, key, time.Now().UTC())
	if res.FailClosed || res.Role != "builder" || res.Grant == nil {
		t.Fatalf("expected valid builder grant resolution, got %+v", res)
	}

	badRes := resolveHeadlessACPGrantRole(filepath.Join(t.TempDir(), "missing.json"), root, func(string) string { return "" }, key, time.Now().UTC())
	if !badRes.FailClosed {
		t.Fatalf("expected missing explicit --grant to fail closed, got %+v", badRes)
	}
}

// TestHelperAgyACPServer simulates live agy acp v1.5.27 protocol rules.
func TestHelperAgyACPServer(t *testing.T) {
	if os.Getenv("GEMINI_API_KEY") != "sk-agy-headless-test" {
		return
	}
	var authenticated bool
	var configSteps []string
	br := bufio.NewReader(os.Stdin)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			var rawParams map[string]json.RawMessage
			_ = json.Unmarshal(req.Params, &rawParams)
			if strings.TrimSpace(string(rawParams["clientCapabilities"])) != "{}" {
				os.Exit(3)
			}
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "Antigravity ACP Server", "version": "1.5.27"},
					"authMethods": []map[string]any{
						{"id": "oauth-personal"},
						{"id": "gemini-api-key"},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "authenticate":
			var p struct {
				MethodID string `json:"methodId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.MethodID != "gemini-api-key" {
				os.Exit(4)
			}
			authenticated = true
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/new":
			if !authenticated {
				os.Exit(5)
			}
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": "agy-sess-1",
					"configOptions": []map[string]any{
						{"id": "model", "currentValue": "gemini-3.1-pro", "options": []map[string]any{{"value": "gemini-4-hydrogen"}}},
						{"id": "thought_level", "currentValue": "low", "options": []map[string]any{{"value": "low"}, {"value": "high"}}},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(req.Params, &p)
			configSteps = append(configSteps, p.ConfigID+"="+p.Value)
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"configOptions": []map[string]any{
						{"id": "model", "currentValue": "gemini-4-hydrogen", "options": []map[string]any{{"value": "gemini-4-hydrogen"}}},
						{"id": "thought_level", "currentValue": "high", "options": []map[string]any{{"value": "low"}, {"value": "medium"}, {"value": "high"}, {"value": "xhigh"}}},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(resp))
		case "session/prompt":
			if len(configSteps) != 2 || configSteps[0] != "model=gemini-4-hydrogen" || configSteps[1] != "thought_level=high" {
				os.Exit(6)
			}
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"_meta": map[string]any{
						"usage": map[string]any{
							"inputTokens":  1000,
							"cachedTokens": 250,
							"outputTokens": 200,
						},
					},
				},
			})
			upd, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "agy-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "AGY_ACP_OK"},
					},
				},
			})
			fmt.Fprintln(os.Stdout, string(upd))
			fmt.Fprintln(os.Stdout, string(resp))
		}
	}
}
