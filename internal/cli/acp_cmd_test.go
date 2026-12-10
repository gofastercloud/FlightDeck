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

	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
	"github.com/gofastercloud/FlightDeck/internal/runtime"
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
