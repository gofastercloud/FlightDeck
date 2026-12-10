package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
	"github.com/gofastercloud/bordersquirrel/internal/web"
	"github.com/gofastercloud/bordersquirrel/internal/webpush"
)

const defaultHealthProbeTimeout = 2 * time.Second

func webUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: flightdeck web <subcommand> [flags]

Subcommands:
  serve   Run the loopback-hardened web console, SSE hub, and approval engine
  status  Show web console health, origin, push subscription count, and Funnel state
  init    Generate or load VAPID keys and print public key and state paths
  daemon  Manage always-on launchd (macOS) or systemd --user (Linux) service (--install|--uninstall|--print)`)
}

type webRuntimeDeps struct {
	Runner         WebCommandRunner
	LookPath       func(string) (string, error)
	Getenv         func(string) string
	VAPIDPath         string
	SubsPath          string
	WebAuthnCredsPath string
	HTTPClient        *http.Client
	DaemonOpts     *DaemonOptions
	DiscoverOrigin func() string
	// GitEmail returns `git config --get user.email`; injectable for tests.
	GitEmail func() string
}

func runWebCmd(args []string, stdout, stderr io.Writer) int {
	return runWebCmdWithDeps(args, stdout, stderr, webRuntimeDeps{})
}

func runWebCmdWithDeps(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		webUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "serve":
		return runWebServe(rest, stdout, stderr, deps)
	case "status":
		return runWebStatus(rest, stdout, stderr, deps)
	case "init":
		return runWebInit(rest, stdout, stderr, deps)
	case "daemon":
		return runWebDaemon(rest, stdout, stderr, deps)
	case "-h", "--help", "help":
		webUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown web subcommand %q\n", sub)
		webUsage(stderr)
		return 2
	}
}

func resolveWebRunner(deps webRuntimeDeps) WebCommandRunner {
	if deps.Runner != nil {
		return deps.Runner
	}
	return execWebCommandRunner{}
}

func resolveWebGetenv(deps webRuntimeDeps) func(string) string {
	if deps.Getenv != nil {
		return deps.Getenv
	}
	return os.Getenv
}

func resolveOriginDiscoverer(deps webRuntimeDeps) func() string {
	if deps.DiscoverOrigin != nil {
		return deps.DiscoverOrigin
	}
	runner := resolveWebRunner(deps)
	return func() string {
		return flightdeck.DiscoverTailscaleOrigin(func(name string, args ...string) ([]byte, error) {
			return runner.Run(context.Background(), nil, name, args...)
		})
	}
}

func resolveGitEmail(deps webRuntimeDeps) string {
	if deps.GitEmail != nil {
		return deps.GitEmail()
	}
	out, err := exec.Command("git", "config", "--get", "user.email").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// vapidMailtoFromEmail returns mailto:<email> when email has a real,
// non-local domain; Apple APNs rejects localhost-style subjects.
func vapidMailtoFromEmail(email string) string {
	email = strings.TrimSpace(email)
	if email == "" || strings.ContainsAny(email, " \t\r\n") || strings.Count(email, "@") != 1 {
		return ""
	}
	at := strings.IndexByte(email, '@')
	local, domain := email[:at], strings.ToLower(email[at+1:])
	if local == "" || domain == "" || !strings.Contains(domain, ".") ||
		strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") ||
		strings.HasSuffix(domain, ".local") || strings.HasSuffix(domain, "localhost") {
		return ""
	}
	return "mailto:" + email
}

// vapidHTTPSFromOrigin returns https://<host> for a public (non-IP,
// non-localhost) HTTPS origin, or "".
func vapidHTTPSFromOrigin(origin string) string {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !strings.Contains(host, ".") || net.ParseIP(host) != nil ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, "localhost") {
		return ""
	}
	return "https://" + host
}

// resolveVAPIDSubject applies precedence: explicit -> git email -> https origin
// -> localhost fallback. warn is non-empty only for the fallback.
func resolveVAPIDSubject(explicit, gitEmail, origin string) (subject, warn string) {
	if s := strings.TrimSpace(explicit); s != "" {
		return s, ""
	}
	if s := vapidMailtoFromEmail(gitEmail); s != "" {
		return s, ""
	}
	if s := vapidHTTPSFromOrigin(origin); s != "" {
		return s, ""
	}
	return flightdeck.DefaultWebVAPIDSubject, "VAPID subject defaulted to " + flightdeck.DefaultWebVAPIDSubject +
		"; Apple APNs will reject it. Set --vapid-subject, FLIGHTDECK_WEB_VAPID_SUBJECT, " +
		"or git config user.email."
}

func runWebServe(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	fs := flag.NewFlagSet("web serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listenFlag := fs.String("listen", "", "loopback listen address (default 127.0.0.1:19501)")
	originFlag := fs.String("origin", "", "public HTTPS origin URL (default auto-discovered via Tailscale)")
	basePathFlag := fs.String("base-path", "", "URL base path for the web console (default /bsq)")
	pollFlag := fs.Duration("poll-interval", 0, "fleet and approval poll interval (default 2s)")
	pushDelayFlag := fs.Duration("push-delay", 0, "anti-flap grace window before Web Push (default 1500ms)")
	pushTTLFlag := fs.Duration("push-ttl", 0, "HTTP TTL for Web Push messages (default 1h)")
	subjectFlag := fs.String("vapid-subject", "", "VAPID contact subject (default: mailto:<git user.email>, else https://<tailscale host>)")
	biometricFlag := fs.String("biometric", "", "WebAuthn biometric gate mode: off|approvals|destructive (default off)")
	tsServeFlag := fs.Bool("tailscale-serve", false, "configure tailscale serve --bg --set-path <base-path> http://<listen><base-path> on startup")
	projectFlag := fs.String("project", "", "optional project filter")
	workdirFlag := fs.String("workdir", ".", "working directory for .flightdeck.env lookup")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	getenv := resolveWebGetenv(deps)
	runner := resolveWebRunner(deps)
	cfg := flightdeck.ResolveWebConfig(*workdirFlag, flightdeck.WebConfig{
		ListenAddr:   *listenFlag,
		PublicOrigin: *originFlag,
		BasePath:     *basePathFlag,
		PollInterval: *pollFlag,
		PushDelay:    *pushDelayFlag,
		PushTTL:      *pushTTLFlag,
		VAPIDSubject: *subjectFlag,
		Biometric:    *biometricFlag,
	}, getenv, resolveOriginDiscoverer(deps))

	basePath, err := flightdeck.NormalizeWebBasePath(cfg.BasePath)
	if err != nil {
		fmt.Fprintf(stderr, "flightdeck web serve: %v\n", err)
		return 1
	}
	cfg.BasePath = basePath

	explicitSubject := flightdeck.ResolveStringConfig(*subjectFlag, *workdirFlag, flightdeck.EnvWebVAPIDSubject, "", getenv)
	subject, warn := resolveVAPIDSubject(explicitSubject, resolveGitEmail(deps), cfg.PublicOrigin)
	cfg.VAPIDSubject = subject
	if warn != "" {
		fmt.Fprintf(stderr, "flightdeck web serve: warning: %s\n", warn)
	}

	srv, approvals, sse, err := buildWebServeServer(cfg, *projectFlag, deps, runner)
	if err != nil {
		fmt.Fprintf(stderr, "flightdeck web serve: %v\n", err)
		return 1
	}

	if err := srv.ValidateBindAddress(); err != nil {
		fmt.Fprintf(stderr, "flightdeck web serve: %v\n", err)
		return 1
	}

	if *tsServeFlag {
		target := "http://" + cfg.ListenAddr
		if cfg.BasePath != "/" {
			target += cfg.BasePath
		}
		if out, err := runner.Run(context.Background(), nil, "tailscale", "serve", "--bg", "--set-path", cfg.BasePath, target); err != nil {
			fmt.Fprintf(stderr, "bsq web serve: tailscale serve --bg --set-path %s %s: %v (%s)\n", cfg.BasePath, target, err, strings.TrimSpace(string(out)))
			return 1
		}
		if cfg.BasePath == flightdeck.DefaultWebBasePath {
			legacyTarget := "http://" + cfg.ListenAddr + flightdeck.LegacyWebBasePath
			if out, err := runner.Run(context.Background(), nil, "tailscale", "serve", "--bg", "--set-path", flightdeck.LegacyWebBasePath, legacyTarget); err != nil {
				fmt.Fprintf(stderr, "bsq web serve: warning: tailscale serve --bg --set-path %s %s: %v (%s)\n", flightdeck.LegacyWebBasePath, legacyTarget, err, strings.TrimSpace(string(out)))
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go runWebPollLoop(ctx, cfg.PollInterval, approvals, sse, stderr)

	listenPath := cfg.BasePath
	if listenPath == "/" {
		listenPath = ""
	}
	fmt.Fprintf(stdout, "flightdeck web listening on http://%s%s", cfg.ListenAddr, listenPath)
	if pubURL := formatPublicWebURL(cfg.PublicOrigin, cfg.BasePath); pubURL != "" {
		fmt.Fprintf(stdout, " (origin %s)", pubURL)
	}
	fmt.Fprintln(stdout)

	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(stderr, "flightdeck web serve: %v\n", err)
		return 1
	}
	return 0
}

func buildWebServeServer(cfg flightdeck.WebConfig, project string, deps webRuntimeDeps, runner WebCommandRunner) (*web.Server, *web.ApprovalEngine, *web.SSEHub, error) {
	basePath, err := flightdeck.NormalizeWebBasePath(cfg.BasePath)
	if err != nil {
		return nil, nil, nil, err
	}
	biometricMode, err := flightdeck.ValidateWebBiometric(cfg.Biometric)
	if err != nil {
		return nil, nil, nil, err
	}

	vapid, err := webpush.LoadOrCreateVAPIDKeys(deps.VAPIDPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load VAPID keys: %w", err)
	}
	hmacSecret := make([]byte, 32)
	vapid.PrivateKey.D.FillBytes(hmacSecret)

	webauthnGate, err := web.NewWebAuthnGate(web.WebAuthnConfig{
		Mode:       biometricMode,
		RPID:       resolveWebAuthnRPID(cfg.PublicOrigin),
		RPName:     "BorderSquirrel",
		CredsPath:  deps.WebAuthnCredsPath,
		HMACSecret: hmacSecret,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init webauthn gate: %w", err)
	}
	store := webpush.NewStore(deps.SubsPath)
	sender := webpush.NewSender(vapid, store, cfg.VAPIDSubject)
	pushAdapter := &WebPushAdapter{
		Sender:   sender,
		TTL:      cfg.PushTTL,
		Origin:   cfg.PublicOrigin,
		BasePath: basePath,
	}

	sse := web.NewSSEHub(web.DefaultSSEKeepalive, 64)
	rexSrc := &RexSourceAdapter{
		Project: project,
		Runner:  runner,
	}
	escSrc := &EscalationSourceAdapter{
		Project: project,
		Runner:  runner,
	}
	dispatcher := &ActionDispatcherAdapter{
		Runner: runner,
	}
	workspaceResolver := &FleetWorkspaceResolver{
		Project: project,
	}
	approvals := web.NewApprovalEngine(web.ApprovalEngineConfig{
		ApprovalGrace: cfg.PushDelay,
		CaptureLines:  web.DefaultCaptureLines,
		OnResolved:    NewApprovalLedgerSink(workspaceResolver, ""),
	}, rexSrc, escSrc, dispatcher, pushAdapter, sse)
	docsBackend := &web.RemoteDocBackend{
		Local: &web.LocalDocBackend{
			Resolver: workspaceResolver,
		},
		Resolver: workspaceResolver,
		Remote: web.RexRemoteAdapter{
			Client: flightdeck.NewRexRemoteClient(flightdeck.RexRemoteOptions{}),
		},
	}
	chatBridge := web.NewChatBridge(
		&web.DefaultChatSource{Resolver: workspaceResolver},
		web.DefaultChatSender{},
		sse,
		0,
		0,
		nil,
	)

	srv := web.NewServer(web.Config{
		ListenAddr:    cfg.ListenAddr,
		PollInterval:  cfg.PollInterval,
		ApprovalGrace: cfg.PushDelay,
		PushTTL:       cfg.PushTTL,
		Project:       project,
		BasePath:      basePath,
	}, web.ServerDependencies{
		Approvals: approvals,
		Docs:      docsBackend,
		Chat:      chatBridge,
		SSE:       sse,
		WebAuthn:  webauthnGate,
		ExtraRoutes: func(mux *http.ServeMux) {
			RegisterPushRoutes(mux, vapid, store, sender, cfg.PublicOrigin, basePath)
		},
		StaticHandler: web.NewStaticHandlerWithBasePath(basePath),
	})
	return srv, approvals, sse, nil
}

func resolveWebAuthnRPID(publicOrigin string) string {
	trimmed := strings.TrimSpace(publicOrigin)
	if trimmed == "" {
		return "localhost"
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return "localhost"
	}
	host := strings.ToLower(u.Hostname())
	if host == "127.0.0.1" || host == "::1" {
		return "localhost"
	}
	return host
}

func runWebPollLoop(ctx context.Context, interval time.Duration, approvals *web.ApprovalEngine, sse *web.SSEHub, stderr io.Writer) {
	if interval <= 0 {
		interval = flightdeck.DefaultWebPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	pollOnce := func() {
		if approvals != nil {
			if err := approvals.Poll(ctx); err != nil && stderr != nil && ctx.Err() == nil {
				fmt.Fprintf(stderr, "flightdeck web poll: %v\n", err)
			}
		}
		if sse != nil {
			sse.Broadcast(web.SSEEvent{
				Type: web.EventFleetTick,
				Data: map[string]any{
					"ts": time.Now().UTC(),
				},
			})
		}
	}

	pollOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pollOnce()
		}
	}
}

type webStatusReport struct {
	ListenAddr        string `json:"listen_addr"`
	PublicOrigin      string `json:"public_origin,omitempty"`
	BasePath          string `json:"base_path,omitempty"`
	PublicURL         string `json:"public_url,omitempty"`
	Healthy           bool   `json:"healthy"`
	HealthDetail      string `json:"health_detail,omitempty"`
	SubscriptionCount int    `json:"subscription_count"`
	FunnelStatus      string `json:"funnel_status"`
	FunnelDetail      string `json:"funnel_detail"`
}

func formatPublicWebURL(origin, basePath string) string {
	o := strings.TrimRight(strings.TrimSpace(origin), "/")
	if o == "" {
		return ""
	}
	if basePath == "" || basePath == "/" {
		return o + "/"
	}
	return o + basePath + "/"
}

func runWebStatus(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	fs := flag.NewFlagSet("web status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listenFlag := fs.String("listen", "", "loopback listen address to probe")
	originFlag := fs.String("origin", "", "public HTTPS origin URL")
	basePathFlag := fs.String("base-path", "", "URL base path for the web console (default /bsq)")
	workdirFlag := fs.String("workdir", ".", "working directory for .flightdeck.env lookup")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	getenv := resolveWebGetenv(deps)
	runner := resolveWebRunner(deps)
	cfg := flightdeck.ResolveWebConfig(*workdirFlag, flightdeck.WebConfig{
		ListenAddr:   *listenFlag,
		PublicOrigin: *originFlag,
		BasePath:     *basePathFlag,
	}, getenv, resolveOriginDiscoverer(deps))

	basePath, err := flightdeck.NormalizeWebBasePath(cfg.BasePath)
	if err != nil {
		fmt.Fprintf(stderr, "flightdeck web status: %v\n", err)
		return 1
	}

	client := deps.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultHealthProbeTimeout}
	}

	healthy := false
	healthDetail := "unreachable"
	healthURL := "http://" + cfg.ListenAddr + "/api/v1/health"
	resp, err := client.Get(healthURL)
	if err != nil {
		healthDetail = err.Error()
	} else {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			healthy = true
			healthDetail = "ok"
		} else {
			healthDetail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	}

	store := webpush.NewStore(deps.SubsPath)
	subs, subErr := store.List()
	subCount := len(subs)
	if subErr != nil {
		subCount = 0
	}

	port := "19501"
	if _, p, splitErr := net.SplitHostPort(cfg.ListenAddr); splitErr == nil && p != "" {
		port = p
	}
	funnelRes := flightdeck.CheckTailscaleFunnel(port, false, deps.LookPath, func(name string, args ...string) ([]byte, error) {
		return runner.Run(context.Background(), nil, name, args...)
	})

	rep := webStatusReport{
		ListenAddr:        cfg.ListenAddr,
		PublicOrigin:      cfg.PublicOrigin,
		BasePath:          basePath,
		PublicURL:         formatPublicWebURL(cfg.PublicOrigin, basePath),
		Healthy:           healthy,
		HealthDetail:      healthDetail,
		SubscriptionCount: subCount,
		FunnelStatus:      string(funnelRes.Status),
		FunnelDetail:      funnelRes.Detail,
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}

	healthLabel := "DOWN"
	if rep.Healthy {
		healthLabel = "UP"
	}
	originLabel := rep.PublicURL
	if originLabel == "" {
		originLabel = rep.PublicOrigin
	}
	if originLabel == "" {
		originLabel = "(not configured)"
	}
	fmt.Fprintf(stdout, "Health:        %s (%s)\n", healthLabel, rep.HealthDetail)
	fmt.Fprintf(stdout, "Listen:        http://%s\n", rep.ListenAddr)
	fmt.Fprintf(stdout, "Origin:        %s\n", originLabel)
	fmt.Fprintf(stdout, "BasePath:      %s\n", rep.BasePath)
	fmt.Fprintf(stdout, "Subscriptions: %d\n", rep.SubscriptionCount)
	fmt.Fprintf(stdout, "Funnel:        %s (%s)\n", rep.FunnelStatus, rep.FunnelDetail)
	return 0
}

func runWebInit(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	fs := flag.NewFlagSet("web init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	vapidFlag := fs.String("vapid-path", deps.VAPIDPath, "VAPID key file path")
	subsFlag := fs.String("subs-path", deps.SubsPath, "subscription store file path")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	vapidPath := strings.TrimSpace(*vapidFlag)
	if vapidPath == "" {
		vapidPath = webpush.DefaultVAPIDPath()
	}
	keys, err := webpush.LoadOrCreateVAPIDKeys(vapidPath)
	if err != nil {
		fmt.Fprintf(stderr, "flightdeck web init: %v\n", err)
		return 1
	}
	store := webpush.NewStore(*subsFlag)

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]string{
			"public_key": keys.PublicKey,
			"vapid_path": vapidPath,
			"subs_path":  store.Path(),
		})
		return 0
	}

	fmt.Fprintf(stdout, "VAPID public key: %s\n", keys.PublicKey)
	fmt.Fprintf(stdout, "VAPID key file:   %s\n", vapidPath)
	fmt.Fprintf(stdout, "Subs store file:  %s\n", store.Path())
	return 0
}

func runWebDaemon(args []string, stdout, stderr io.Writer, deps webRuntimeDeps) int {
	fs := flag.NewFlagSet("web daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	installFlag := fs.Bool("install", false, "install and start the OS service unit")
	uninstallFlag := fs.Bool("uninstall", false, "stop and remove the OS service unit")
	printFlag := fs.Bool("print", false, "print the generated service unit without installing")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	modeCount := 0
	if *installFlag {
		modeCount++
	}
	if *uninstallFlag {
		modeCount++
	}
	if *printFlag {
		modeCount++
	}
	if modeCount != 1 {
		fmt.Fprintln(stderr, "flightdeck web daemon: specify exactly one of --install, --uninstall, or --print")
		return 2
	}

	var opts DaemonOptions
	if deps.DaemonOpts != nil {
		opts = *deps.DaemonOpts
	}
	if opts.Stdout == nil {
		opts.Stdout = stdout
	}
	if opts.Runner == nil && deps.Runner != nil {
		opts.Runner = deps.Runner
	}
	if opts.Getenv == nil && deps.Getenv != nil {
		opts.Getenv = deps.Getenv
	}

	var err error
	switch {
	case *printFlag:
		err = PrintDaemon(opts)
	case *installFlag:
		err = InstallDaemon(context.Background(), opts)
	case *uninstallFlag:
		err = UninstallDaemon(context.Background(), opts)
	}
	if err != nil {
		fmt.Fprintf(stderr, "flightdeck web daemon: %v\n", err)
		return 1
	}
	return 0
}
