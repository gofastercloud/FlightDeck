package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acp"
	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/runtime"
)

type headlessACPOptions struct {
	Session             string
	Workdir             string
	Model               string
	ThoughtLevel        string
	Prompt              string
	ACPCommand          string
	EnvFile             string
	GrantPath           string
	MaxParallelBuilders int
	Timeout             time.Duration
	AutoApprove         bool
	AuthMethodID        string
	UseHeadlessPTY      bool
	Getenv              func(string) string
	ACPArgv             []string
	NewRuntimeDriver    func(runtime.DriverOptions) (runtime.Driver, error)
}

func runACPSubcommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	session := fs.String("session", flightdeck.ResolveSessionEnv(os.Getenv), "session label for policy/approval context")
	workdir := fs.String("workdir", ".", "working directory for the ACP session")
	model := fs.String("model", "", "model override (defaults to BSQ_MODEL_COS / backend default)")
	thoughtLevel := fs.String("thought-level", "", "ACP thought level: low, medium, high, or xhigh (defaults to BSQ_ACP_THOUGHT_LEVEL)")
	prompt := fs.String("prompt", "", "prompt text to execute via ACP session/prompt")
	acpCmd := fs.String("acp-cmd", "", "ACP subprocess command (defaults to BSQ_ACP_COMMAND or 'opencode acp')")
	envFile := fs.String("env-file", "", "optional 0600 env file injected only into ACP subprocess env")
	authMethod := fs.String("auth-method", "", "explicit ACP authenticate methodId (defaults to BSQ_ACP_AUTH_METHOD or auto gemini-api-key)")
	grantPath := fs.String("grant", "", "optional path to signed worktree-grant.json (defaults to .bsq/worktree-grant.json in workdir)")
	maxParallelBuilders := fs.Int("max-parallel-builders", 0, "maximum parallel builder workers (defaults to BSQ_MAX_PARALLEL_BUILDERS or 2)")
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
		Session:             *session,
		Workdir:             *workdir,
		Model:               *model,
		ThoughtLevel:        *thoughtLevel,
		Prompt:              *prompt,
		ACPCommand:          *acpCmd,
		EnvFile:             *envFile,
		GrantPath:           *grantPath,
		MaxParallelBuilders: *maxParallelBuilders,
		AuthMethodID:        *authMethod,
		Timeout:             *timeout,
		AutoApprove:         *autoApprove,
		UseHeadlessPTY:      rt == runtime.RuntimeHeadless,
		Getenv:              os.Getenv,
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
	roleRes := resolveHeadlessACPGrantRole(opts.GrantPath, workdir, getenv, grantKey, time.Now().UTC())

	var outMu sync.Mutex
	var streamedAny bool
	var lastEndedWithNewline bool
	var lastStreamUsage *acp.UsageStats

	client, err := acp.NewClient(ctx, acp.Config{
		Workdir: workdir,
		Command: acpCmd,
		Argv:    opts.ACPArgv,
		Env:     extraEnv,
		OnUpdate: func(u acp.SessionUpdate) {
			outMu.Lock()
			if u.Usage != nil {
				lastStreamUsage = u.Usage
			}
			if u.SessionUpdate == "agent_message_chunk" && u.Content != nil && u.Content.Text != "" {
				_, _ = io.WriteString(stdout, u.Content.Text)
				streamedAny = true
				lastEndedWithNewline = strings.HasSuffix(u.Content.Text, "\n")
			}
			outMu.Unlock()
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

	hasGeminiKey := strings.TrimSpace(getenv("GEMINI_API_KEY")) != "" || envSliceHasKey(extraEnv, "GEMINI_API_KEY")
	authMethodID := strings.TrimSpace(opts.AuthMethodID)
	if authMethodID == "" {
		authMethodID = flightdeck.ResolveStringConfig("", workdir, flightdeck.EnvACPAuthMethod, "", getenv)
	}
	if authMethodID == "" && client.HasAuthMethod(acp.AuthMethodGeminiAPIKey) && hasGeminiKey {
		authMethodID = acp.AuthMethodGeminiAPIKey
	}
	if authMethodID != "" {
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

	thoughtLevel := strings.TrimSpace(opts.ThoughtLevel)
	if thoughtLevel == "" {
		thoughtLevel = flightdeck.ResolveStringConfig("", workdir, flightdeck.EnvACPThoughtLevel, "", getenv)
	}
	if strings.TrimSpace(opts.Model) != "" || thoughtLevel != "" {
		if _, err := client.ConfigureModelAndThoughtLevel(ctx, sessRes.SessionID, model, thoughtLevel, sessRes.ConfigOptions); err != nil {
			fmt.Fprintf(stderr, "bsq acp: configure model/thought_level: %v\n", err)
			return 1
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
	usage := promptRes.Usage
	if usage == nil {
		usage = lastStreamUsage
	}
	outMu.Unlock()

	recordACPLedgerUsage(workdir, session, model, authMethodID, hasGeminiKey, usage, stderr)

	return 0
}

func envSliceHasKey(env []string, key string) bool {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) && strings.TrimSpace(strings.TrimPrefix(entry, prefix)) != "" {
			return true
		}
	}
	return false
}

func resolveHeadlessACPGrantRole(explicitGrantPath, workdir string, getenv func(string) string, grantKey []byte, now time.Time) flightdeck.RoleResolution {
	gp := strings.TrimSpace(explicitGrantPath)
	if gp == "" {
		return flightdeck.ResolveEffectiveRole(workdir, []string{workdir}, getenv, grantKey, now)
	}
	data, err := os.ReadFile(gp)
	if err != nil {
		return flightdeck.RoleResolution{
			GrantPath:  gp,
			FailClosed: true,
			DenyReason: fmt.Sprintf("read worktree grant %s: %v", gp, err),
		}
	}
	var grant flightdeck.WorktreeGrant
	if err := json.Unmarshal(data, &grant); err != nil {
		return flightdeck.RoleResolution{
			GrantPath:  gp,
			FailClosed: true,
			DenyReason: fmt.Sprintf("parse worktree grant %s: %v", gp, err),
		}
	}
	if len(grantKey) == 0 {
		return flightdeck.RoleResolution{
			GrantPath:  gp,
			FailClosed: true,
			DenyReason: "worktree grant present but signing key is unavailable",
		}
	}
	canonicalCwd := workdir
	if resolved, err := filepath.EvalSymlinks(workdir); err == nil {
		canonicalCwd = resolved
	}
	if err := flightdeck.VerifyWorktreeGrant(grant, canonicalCwd, grantKey, now); err != nil {
		return flightdeck.RoleResolution{
			GrantPath:  gp,
			FailClosed: true,
			DenyReason: err.Error(),
		}
	}
	return flightdeck.RoleResolution{
		Role:      grant.Role,
		Grant:     &grant,
		GrantPath: gp,
	}
}

func recordACPLedgerUsage(workdir, session, model, authMethodID string, hasGeminiKey bool, usage *acp.UsageStats, stderr io.Writer) {
	if strings.TrimSpace(workdir) == "" {
		return
	}
	info, err := os.Stat(workdir)
	if err != nil || !info.IsDir() {
		return
	}
	ledgerDir := flightdeck.ResolveLedgerDir(workdir)
	store, _, err := ledger.Open(ledger.Options{
		Dir:   ledgerDir,
		Fsync: ledger.FsyncCritical,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acp: warning: open ledger %s: %v\n", ledgerDir, err)
		return
	}
	defer func() {
		_ = store.Close()
	}()

	var inTok, cachedTok, outTok int64
	if usage != nil {
		inTok = usage.InputTokens
		cachedTok = usage.CachedTokens
		outTok = usage.OutputTokens
	}
	provider := "acp"
	if hasGeminiKey || authMethodID == acp.AuthMethodGeminiAPIKey || strings.Contains(strings.ToLower(model), "gemini") {
		provider = "google-ai"
	}
	credMode := "local_sub"
	if hasGeminiKey || authMethodID == acp.AuthMethodGeminiAPIKey {
		credMode = "byok"
	}
	estCost := flightdeck.EstimateCostMicrosUSD(model, inTok, cachedTok, outTok)
	payload, _ := json.Marshal(map[string]any{"model": model})
	if _, err := store.Append(ledger.Envelope{
		Type:    ledger.EventTurnCompleted,
		Session: session,
		Pane:    "acp",
		Payload: payload,
		Usage: &ledger.UsageAttribution{
			Backend:          "acp",
			Provider:         provider,
			Model:            model,
			CredentialMode:   credMode,
			InputTokens:      inTok,
			CachedTokens:     cachedTok,
			OutputTokens:     outTok,
			EstCostMicrosUSD: estCost,
		},
	}); err != nil {
		fmt.Fprintf(stderr, "bsq acp: warning: append ledger usage: %v\n", err)
	}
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
