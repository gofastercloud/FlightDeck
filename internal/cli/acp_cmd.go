package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/acp"
	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
	"github.com/gofastercloud/FlightDeck/internal/runtime"
)

type headlessACPOptions struct {
	Session          string
	Workdir          string
	Model            string
	Prompt           string
	ACPCommand       string
	EnvFile          string
	Timeout          time.Duration
	AutoApprove      bool
	AuthMethodID     string
	UseHeadlessPTY   bool
	Getenv           func(string) string
	ACPArgv          []string
	NewRuntimeDriver func(runtime.DriverOptions) (runtime.Driver, error)
}

func runACPSubcommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	session := fs.String("session", flightdeck.ResolveSessionEnv(os.Getenv), "session label for policy/approval context")
	workdir := fs.String("workdir", ".", "working directory for the ACP session")
	model := fs.String("model", "", "model override (defaults to BSQ_MODEL_COS / backend default)")
	prompt := fs.String("prompt", "", "prompt text to execute via ACP session/prompt")
	acpCmd := fs.String("acp-cmd", "", "ACP subprocess command (defaults to BSQ_ACP_COMMAND or 'opencode acp')")
	envFile := fs.String("env-file", "", "optional 0600 env file injected only into ACP subprocess env")
	timeout := fs.Duration("timeout", 0, "ACP execution timeout (defaults to BSQ_ACP_TIMEOUT or 5m)")
	autoApprove := fs.Bool("auto-approve", false, "auto-approve in-scope ACP tool permissions")
	runtimeFlag := fs.String("runtime", flightdeck.LookupEnvDual(nil, flightdeck.EnvRuntime), "runtime driver: rex or headless")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	rt, err := flightdeck.ResolveRuntime(*runtimeFlag, *workdir, os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "bsq acp: %v\n", err)
		return 1
	}

	return runHeadlessACP(context.Background(), headlessACPOptions{
		Session:        *session,
		Workdir:        *workdir,
		Model:          *model,
		Prompt:         *prompt,
		ACPCommand:     *acpCmd,
		EnvFile:        *envFile,
		Timeout:        *timeout,
		AutoApprove:    *autoApprove,
		UseHeadlessPTY: rt == runtime.RuntimeHeadless,
		Getenv:         os.Getenv,
	}, stdout, stderr)
}

func runHeadlessACP(parentCtx context.Context, opts headlessACPOptions, stdout, stderr io.Writer) int {
	if strings.TrimSpace(opts.Prompt) == "" {
		fmt.Fprintln(stderr, "bsq acp: --prompt is required in headless ACP mode")
		return 2
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" || workdir == "." {
		if cwd, err := os.Getwd(); err == nil {
			workdir = cwd
		}
	}
	if abs, err := filepath.Abs(workdir); err == nil {
		workdir = abs
	}

	roleCfg := flightdeck.ResolveRoleModelConfig(workdir, flightdeck.BackendACP, getenv)
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = roleCfg.CoS
	}
	acpCmd := strings.TrimSpace(opts.ACPCommand)
	if acpCmd == "" {
		acpCmd = roleCfg.ACPCommand
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = roleCfg.ACPTimeout
	}

	var extraEnv []string
	if strings.TrimSpace(opts.EnvFile) != "" {
		bundle, err := flightdeck.LoadSecretEnv(opts.EnvFile)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acp: %v\n", err)
			return 1
		}
		defer bundle.Scrub()
		extraEnv = bundle.ApplyToEnv(extraEnv)
	}
	extraEnv = injectGeminiEnvAlias(extraEnv, getenv)
	if roleCfg.ProviderEndpoint != "" {
		extraEnv = append(extraEnv, "BSQ_PROVIDER_ENDPOINT="+roleCfg.ProviderEndpoint)
	}

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = "FD-headless"
	}

	// Exercise the Linux headless PTY driver when --runtime headless is active.
	var ptyDriver runtime.Driver
	var ptyBlockID string
	if opts.UseHeadlessPTY {
		newDrv := opts.NewRuntimeDriver
		if newDrv == nil {
			newDrv = runtime.NewDriver
		}
		drv, err := newDrv(runtime.DriverOptions{Runtime: runtime.RuntimeHeadless})
		if err != nil && !strings.Contains(err.Error(), "only supported on Linux") {
			fmt.Fprintf(stderr, "bsq acp: headless runtime init: %v\n", err)
			return 1
		}
		if drv != nil {
			ptyDriver = drv
			if err := ptyDriver.EnsureSession(ctx, session, workdir); err != nil {
				fmt.Fprintf(stderr, "bsq acp: headless ensure session: %v\n", err)
				return 1
			}
			ptyBlockID, _ = ptyDriver.SpawnBlock(ctx, runtime.BlockSpec{
				Session: session,
				Label:   "acp",
				Workdir: workdir,
				Argv:    []string{"sh", "-c", "printf '\\033]7501;working\\007'; sleep 0.1"},
			})
			defer func() {
				if ptyBlockID != "" {
					_ = ptyDriver.CloseBlock(context.Background(), session, ptyBlockID)
				}
			}()
		}
	}

	// Resolve WorktreeGrant / effective role if present in workdir so policy bridge enforces scope.
	var grantKey []byte
	if keyPath := flightdeck.ResolveGrantKeyPath("", workdir, getenv); keyPath != "" {
		if b, err := os.ReadFile(keyPath); err == nil {
			grantKey = b
		}
	}
	roleRes := flightdeck.ResolveEffectiveRole(workdir, []string{workdir}, getenv, grantKey, time.Now().UTC())

	var outMu sync.Mutex
	var streamedAny bool
	var lastEndedWithNewline bool

	client, err := acp.NewClient(ctx, acp.Config{
		Workdir: workdir,
		Command: acpCmd,
		Argv:    opts.ACPArgv,
		Env:     extraEnv,
		OnUpdate: func(u acp.SessionUpdate) {
			if u.SessionUpdate == "agent_message_chunk" && u.Content != nil && u.Content.Text != "" {
				outMu.Lock()
				_, _ = io.WriteString(stdout, u.Content.Text)
				streamedAny = true
				lastEndedWithNewline = strings.HasSuffix(u.Content.Text, "\n")
				outMu.Unlock()
			}
		},
		OnPermission: acp.NewGrantPolicyPermissionHandler(acp.PolicyBridgeConfig{
			Role:               roleRes.Role,
			Grant:              roleRes.Grant,
			FailClosed:         roleRes.FailClosed,
			DenyReason:         roleRes.DenyReason,
			Cwd:                workdir,
			Session:            session,
			AutoApproveInScope: opts.AutoApprove,
		}),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acp: start client: %v\n", err)
		return 1
	}
	defer func() {
		_ = client.Close()
	}()

	if _, err := client.Initialize(ctx, acp.InitializeParams{}); err != nil {
		fmt.Fprintf(stderr, "bsq acp: initialize: %v\n", err)
		return 1
	}
	if authMethodID := strings.TrimSpace(opts.AuthMethodID); authMethodID != "" {
		if _, err := client.Authenticate(ctx, acp.AuthenticateParams{MethodID: authMethodID}); err != nil {
			fmt.Fprintf(stderr, "bsq acp: authenticate: %v\n", err)
			return 1
		}
	}
	sessRes, err := client.NewSession(ctx, acp.NewSessionParams{
		Cwd:   workdir,
		Model: model,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acp: session/new: %v\n", err)
		return 1
	}
	if strings.TrimSpace(opts.Model) != "" {
		if err := client.SetModel(ctx, sessRes.SessionID, model); err != nil {
			var rpcErr *acp.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
				fmt.Fprintf(stderr, "bsq acp: warning: session/set_model unsupported: %v\n", err)
			} else {
				fmt.Fprintf(stderr, "bsq acp: session/set_model: %v\n", err)
				return 1
			}
		}
	}
	promptRes, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: sessRes.SessionID,
		Prompt:    []acp.ContentBlock{{Type: "text", Text: opts.Prompt}},
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acp: session/prompt: %v\n", err)
		return 1
	}

	outMu.Lock()
	if !streamedAny && strings.TrimSpace(promptRes.Text) != "" {
		_, _ = io.WriteString(stdout, promptRes.Text)
		lastEndedWithNewline = strings.HasSuffix(promptRes.Text, "\n")
		streamedAny = true
	}
	if streamedAny && !lastEndedWithNewline {
		_, _ = io.WriteString(stdout, "\n")
	}
	outMu.Unlock()

	return 0
}

// injectGeminiEnvAlias ensures GOOGLE_GENERATIVE_AI_API_KEY is populated in
// the child process environment when GEMINI_API_KEY is present and the alias
// is absent, so opencode's Google Gemini provider works with gemini.env.
// Values are only placed into the execve env slice and are never logged.
func injectGeminiEnvAlias(env []string, getenv func(string) string) []string {
	var geminiVal string
	var hasGoogleAlias bool
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case "GEMINI_API_KEY":
			geminiVal = v
		case "GOOGLE_GENERATIVE_AI_API_KEY":
			if strings.TrimSpace(v) != "" {
				hasGoogleAlias = true
			}
		}
	}
	if hasGoogleAlias {
		return env
	}
	if getenv != nil && strings.TrimSpace(getenv("GOOGLE_GENERATIVE_AI_API_KEY")) != "" {
		return env
	}
	if strings.TrimSpace(geminiVal) == "" && getenv != nil {
		geminiVal = getenv("GEMINI_API_KEY")
	}
	if strings.TrimSpace(geminiVal) == "" {
		return env
	}
	return append(env, "GOOGLE_GENERATIVE_AI_API_KEY="+geminiVal)
}
