package gh

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	defaultGHWebBaseURL = "https://github.com"
	defaultSetupTimeout = 5 * time.Minute
	defaultSetupHomeURL = "https://github.com/gofastercloud/bordersquirrel"
)

// SetupOptions configures the guided `bsq gh setup` GitHub App Manifest flow.
type SetupOptions struct {
	Org        string
	AppName    string
	NoBrowser  bool
	Verify     bool
	Timeout    time.Duration
	WebBaseURL string // defaults to "https://github.com"
	APIBaseURL string // defaults to "https://api.github.com"
	ConfigDir  string // defaults to ResolveGHAppConfigDir(Getenv)
	Getenv     func(string) string
	OpenURL    func(string) error
	HTTPClient *http.Client
	Stdout     io.Writer
	Stderr     io.Writer
}

// AppManifest represents GitHub's App Manifest creation payload.
type AppManifest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	RedirectURL        string            `json:"redirect_url"`
	Public             bool              `json:"public"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	DefaultEvents      []string          `json:"default_events"`
}

// SetupResult summarizes a completed manifest setup without exposing secret material.
type SetupResult struct {
	AppID       string
	Slug        string
	Name        string
	HTMLURL     string
	InstallURL  string
	ConfigDir   string
	EnvPath     string
	PrivateKey  string
	AppCreated  bool
	Verified    bool
	InstallID   string
	AccountName string
}

type manifestConversionResponse struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	PEM           string `json:"pem"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
}

type appInstallationSummary struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
}

// BuildAppManifest constructs the minimal-permission BorderSquirrel GitHub App manifest.
func BuildAppManifest(appName, redirectURL string) AppManifest {
	name := strings.TrimSpace(appName)
	if name == "" {
		name = "BorderSquirrel"
	}
	return AppManifest{
		Name:        name,
		URL:         defaultSetupHomeURL,
		RedirectURL: strings.TrimSpace(redirectURL),
		Public:      false,
		DefaultPermissions: map[string]string{
			"contents":      "write",
			"pull_requests": "write",
			"issues":        "write",
			"checks":        "read",
			"metadata":      "read",
		},
		DefaultEvents: []string{},
	}
}

// ParseSetupArgs parses CLI flags for `bsq gh setup`.
func ParseSetupArgs(args []string, base SetupOptions) (SetupOptions, bool, error) {
	opts := base
	fs := flag.NewFlagSet("bsq gh setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Org, "org", opts.Org, "Create the GitHub App under a GitHub organization")
	fs.StringVar(&opts.AppName, "name", opts.AppName, "Custom GitHub App name")
	fs.BoolVar(&opts.NoBrowser, "no-browser", opts.NoBrowser, "Print setup URL instead of opening a browser")
	fs.BoolVar(&opts.Verify, "verify", opts.Verify, "Discover installation ID and verify the configured GitHub App")
	fs.DurationVar(&opts.Timeout, "timeout", cmp.Or(opts.Timeout, defaultSetupTimeout), "Timeout waiting for GitHub callback")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, err
	}
	if fs.NArg() > 0 {
		return opts, false, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return opts, false, nil
}

// SetupUsageText returns help text for `bsq gh setup`.
func SetupUsageText() string {
	return strings.TrimSpace(`
Usage: bsq gh setup [flags]

Guided GitHub App Manifest setup for scoped, least-privilege BorderSquirrel auth.

Flags:
  --org <org>          Create the App under a GitHub organisation instead of your personal account
  --name <name>        Custom GitHub App name (default: BorderSquirrel-<suffix>)
  --no-browser         Print the local setup URL instead of opening a browser
  --verify             Auto-discover installation ID (if unique) and verify the configured App
  --timeout <duration> Timeout waiting for the GitHub callback (default: 5m)
  -h, --help           Show this help message
`) + "\n"
}

// RunGHSetupCLI executes `bsq gh setup` from CLI arguments and returns an exit code.
func RunGHSetupCLI(ctx context.Context, execOpts GHExecOptions, args []string) int {
	stdout := cmp.Or(execOpts.Stdout, io.Writer(os.Stdout))
	stderr := cmp.Or(execOpts.Stderr, io.Writer(os.Stderr))
	opts, help, err := ParseSetupArgs(args, SetupOptions{
		Getenv: execOpts.Getenv,
		Stdout: stdout,
		Stderr: stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq gh setup: %v\n\n%s", err, SetupUsageText())
		return 2
	}
	if help {
		_, _ = io.WriteString(stdout, SetupUsageText())
		return 0
	}
	if opts.Verify {
		if _, err := VerifyGHAppSetup(ctx, opts); err != nil {
			fmt.Fprintf(stderr, "bsq gh setup --verify: %v\n", err)
			return 1
		}
		return 0
	}
	if _, err := RunGHSetup(ctx, opts); err != nil {
		fmt.Fprintf(stderr, "bsq gh setup: %v\n", err)
		return 1
	}
	return 0
}

// RunGHSetup runs the short-lived loopback GitHub App Manifest flow and persists
// github-app.env + github-app.pem with strict 0600 permissions.
func RunGHSetup(ctx context.Context, opts SetupOptions) (SetupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stdout := cmp.Or(opts.Stdout, io.Writer(os.Stdout))
	stderr := cmp.Or(opts.Stderr, io.Writer(os.Stderr))
	get := bsq.ResolveGetenv(opts.Getenv)
	configDir := strings.TrimSpace(opts.ConfigDir)
	if configDir == "" {
		configDir = ResolveGHAppConfigDir(get)
	}
	webBase := cmp.Or(strings.TrimRight(strings.TrimSpace(opts.WebBaseURL), "/"), defaultGHWebBaseURL)
	apiBase := cmp.Or(strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/"), defaultGHAPIBaseURL)
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSetupTimeout
	}
	httpClient := cmp.Or(opts.HTTPClient, &http.Client{Timeout: 15 * time.Second})

	state, err := randomHex(16)
	if err != nil {
		return SetupResult{}, fmt.Errorf("generate CSRF state: %w", err)
	}
	appName := strings.TrimSpace(opts.AppName)
	if appName == "" {
		suffix, err := randomHex(3)
		if err != nil {
			return SetupResult{}, fmt.Errorf("generate app name suffix: %w", err)
		}
		appName = "BorderSquirrel-" + suffix
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return SetupResult{}, fmt.Errorf("listen on loopback: %w", err)
	}
	defer ln.Close()

	baseLocalURL := "http://" + ln.Addr().String()
	callbackURL := baseLocalURL + "/callback"
	manifest := BuildAppManifest(appName, callbackURL)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return SetupResult{}, fmt.Errorf("marshal app manifest: %w", err)
	}
	formAction := manifestFormAction(webBase, opts.Org, state)

	type callbackOutcome struct {
		res SetupResult
		err error
	}
	doneCh := make(chan callbackOutcome, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, renderManifestFormHTML(formAction, string(manifestBytes), state))
	})
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		gotState := q.Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderCallbackErrorHTML("Invalid or missing CSRF state parameter."))
			select {
			case doneCh <- callbackOutcome{err: errors.New("CSRF state mismatch in GitHub callback")}:
			default:
			}
			return
		}
		if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
			msg := "GitHub App creation was cancelled or rejected: " + errParam
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderCallbackErrorHTML(msg))
			select {
			case doneCh <- callbackOutcome{err: errors.New(msg)}:
			default:
			}
			return
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			msg := "Missing conversion code in GitHub callback."
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderCallbackErrorHTML(msg))
			select {
			case doneCh <- callbackOutcome{err: errors.New(msg)}:
			default:
			}
			return
		}

		conv, convErr := exchangeManifestCode(r.Context(), apiBase, code, httpClient)
		if convErr != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, renderCallbackErrorHTML("Failed to exchange manifest code with GitHub."))
			select {
			case doneCh <- callbackOutcome{err: convErr}:
			default:
			}
			return
		}

		saved, saveErr := persistManifestApp(configDir, apiBase, conv)
		if saveErr != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, renderCallbackErrorHTML("Failed to persist GitHub App credentials locally."))
			select {
			case doneCh <- callbackOutcome{err: saveErr}:
			default:
			}
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, renderCallbackSuccessHTML(saved))
		select {
		case doneCh <- callbackOutcome{res: saved}:
		default:
		}
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
		}
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	setupURL := baseLocalURL + "/"
	if opts.NoBrowser {
		fmt.Fprintf(stdout, "Open this URL in your browser to create your BorderSquirrel GitHub App:\n  %s\n", setupURL)
	} else {
		fmt.Fprintf(stdout, "Opening browser for BorderSquirrel GitHub App setup:\n  %s\n", setupURL)
		openFn := opts.OpenURL
		if openFn == nil {
			openFn = openBrowserURL
		}
		if err := openFn(setupURL); err != nil {
			fmt.Fprintf(stderr, "Could not open browser automatically (%v); open the URL above manually.\n", err)
		}
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, timeout)
	defer cancelWait()

	select {
	case out := <-doneCh:
		if out.err != nil {
			return SetupResult{}, out.err
		}
		printSetupNextSteps(stdout, out.res)
		return out.res, nil
	case err := <-serveErrCh:
		return SetupResult{}, fmt.Errorf("loopback setup server error: %w", err)
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return SetupResult{}, fmt.Errorf("timed out after %s waiting for GitHub App setup callback", timeout)
		}
		return SetupResult{}, waitCtx.Err()
	}
}

// VerifyGHAppSetup discovers the GitHub App installation ID if missing (when unique)
// and verifies installation token minting + repository access.
func VerifyGHAppSetup(ctx context.Context, opts SetupOptions) (SetupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stdout := cmp.Or(opts.Stdout, io.Writer(os.Stdout))
	get := bsq.ResolveGetenv(opts.Getenv)
	configDir := strings.TrimSpace(opts.ConfigDir)
	if configDir == "" {
		configDir = ResolveGHAppConfigDir(get)
	}
	envPath := filepath.Join(configDir, "github-app.env")
	envMap, err := loadSecureGHAppEnvFile(envPath)
	if err != nil {
		return SetupResult{}, err
	}
	appID := bsq.FirstNonEmpty(bsq.LookupEnv(get, bsq.EnvGHAppID), envMap[bsq.EnvGHAppID], envMap["GITHUB_APP_ID"], envMap["APP_ID"])
	if appID == "" {
		return SetupResult{}, fmt.Errorf("no GitHub App configured in %s (run 'bsq gh setup' first)", configDir)
	}
	instID := bsq.FirstNonEmpty(bsq.LookupEnv(get, bsq.EnvGHAppInstallationID), envMap[bsq.EnvGHAppInstallationID], envMap["GITHUB_APP_INSTALLATION_ID"], envMap["INSTALLATION_ID"])
	apiBase := cmp.Or(
		strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/"),
		bsq.FirstNonEmpty(bsq.LookupEnv(get, bsq.EnvGHAppAPIBaseURL), envMap[bsq.EnvGHAppAPIBaseURL], envMap["GITHUB_APP_API_BASE_URL"], envMap["API_BASE_URL"]),
		defaultGHAPIBaseURL,
	)
	keyPath := bsq.FirstNonEmpty(bsq.LookupEnv(get, bsq.EnvGHAppPrivateKeyPath), envMap[bsq.EnvGHAppPrivateKeyPath], envMap["GITHUB_APP_PRIVATE_KEY_PATH"], envMap["PRIVATE_KEY_PATH"])
	if keyPath == "" {
		keyPath = filepath.Join(configDir, "github-app.pem")
	} else {
		keyPath = expandHomePrefix(keyPath, get)
	}
	if err := verifyStrict0600File(keyPath, "private key"); err != nil {
		return SetupResult{}, err
	}
	pemBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return SetupResult{}, fmt.Errorf("read GitHub App private key: %w", err)
	}
	rsaKey, err := ParseRSAPrivateKeyPEM(pemBytes)
	if err != nil {
		return SetupResult{}, err
	}
	httpClient := cmp.Or(opts.HTTPClient, &http.Client{Timeout: 15 * time.Second})

	var accountName string
	if instID == "" {
		installs, err := listAppInstallations(ctx, apiBase, appID, rsaKey, httpClient)
		if err != nil {
			return SetupResult{}, err
		}
		switch len(installs) {
		case 0:
			return SetupResult{}, fmt.Errorf("GitHub App %s has no installations yet; install it on your repositories first, then re-run 'bsq gh setup --verify'", appID)
		case 1:
			instID = strconv.FormatInt(installs[0].ID, 10)
			accountName = installs[0].Account.Login
			if err := writeGHAppEnvFile(envPath, appID, instID, apiBase); err != nil {
				return SetupResult{}, err
			}
			fmt.Fprintf(stdout, "Discovered installation %s (%s) and updated %s.\n", instID, cmp.Or(accountName, "account"), envPath)
		default:
			var ids []string
			for _, inst := range installs {
				ids = append(ids, fmt.Sprintf("%d (%s)", inst.ID, cmp.Or(inst.Account.Login, "unknown")))
			}
			return SetupResult{}, fmt.Errorf("multiple installations found for App %s: %s; set %s=<id> in %s", appID, strings.Join(ids, ", "), bsq.EnvGHAppInstallationID, envPath)
		}
	}

	cfg := GHAppConfig{
		AppID:          appID,
		InstallationID: instID,
		PrivateKeyPath: keyPath,
		APIBaseURL:     apiBase,
		HTTPClient:     httpClient,
	}
	client := NewGHClient(apiBase, NewGHAppTokenSource(cfg).For("cos"), httpClient)
	if err := client.VerifyInstallation(ctx); err != nil {
		return SetupResult{}, fmt.Errorf("verify GitHub App installation %s: %w", instID, err)
	}

	fmt.Fprintf(stdout, "GitHub App verified (app %s, installation %s).\nNext: run 'bsq gh api rate_limit' and 'bsq doctor'.\n", appID, instID)
	return SetupResult{
		AppID:       appID,
		InstallID:   instID,
		AccountName: accountName,
		ConfigDir:   configDir,
		EnvPath:     envPath,
		PrivateKey:  keyPath,
		Verified:    true,
	}, nil
}

func manifestFormAction(webBase, org, state string) string {
	org = strings.TrimSpace(org)
	var base string
	if org != "" {
		base = fmt.Sprintf("%s/organizations/%s/settings/apps/new", webBase, url.PathEscape(org))
	} else {
		base = fmt.Sprintf("%s/settings/apps/new", webBase)
	}
	return base + "?state=" + url.QueryEscape(state)
}

func exchangeManifestCode(ctx context.Context, apiBase, code string, client *http.Client) (manifestConversionResponse, error) {
	endpoint := fmt.Sprintf("%s/app-manifests/%s/conversions", apiBase, url.PathEscape(code))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return manifestConversionResponse{}, fmt.Errorf("build conversion request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "bordersquirrel")

	resp, err := client.Do(req)
	if err != nil {
		return manifestConversionResponse{}, fmt.Errorf("manifest conversion request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return manifestConversionResponse{}, fmt.Errorf("read conversion response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errPayload struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &errPayload)
		if msg := strings.TrimSpace(errPayload.Message); msg != "" {
			return manifestConversionResponse{}, fmt.Errorf("GitHub manifest conversion returned HTTP %d: %s", resp.StatusCode, msg)
		}
		return manifestConversionResponse{}, fmt.Errorf("GitHub manifest conversion returned HTTP %d", resp.StatusCode)
	}

	var parsed manifestConversionResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return manifestConversionResponse{}, fmt.Errorf("decode conversion response: %w", err)
	}
	if parsed.ID <= 0 || strings.TrimSpace(parsed.PEM) == "" {
		return manifestConversionResponse{}, errors.New("GitHub manifest conversion response missing app id or private key")
	}
	if _, err := ParseRSAPrivateKeyPEM([]byte(parsed.PEM)); err != nil {
		return manifestConversionResponse{}, fmt.Errorf("invalid RSA private key in conversion response: %w", err)
	}
	return parsed, nil
}

func persistManifestApp(configDir, apiBase string, conv manifestConversionResponse) (SetupResult, error) {
	appID := strconv.FormatInt(conv.ID, 10)
	pemPath := filepath.Join(configDir, "github-app.pem")
	envPath := filepath.Join(configDir, "github-app.env")

	if err := writeSecureFile0600(pemPath, []byte(strings.TrimSpace(conv.PEM)+"\n")); err != nil {
		return SetupResult{}, fmt.Errorf("write %s: %w", pemPath, err)
	}
	if err := writeGHAppEnvFile(envPath, appID, "", apiBase); err != nil {
		return SetupResult{}, fmt.Errorf("write %s: %w", envPath, err)
	}

	htmlURL := strings.TrimRight(strings.TrimSpace(conv.HTMLURL), "/")
	installURL := ""
	if htmlURL != "" {
		installURL = htmlURL + "/installations/new"
	}
	return SetupResult{
		AppID:      appID,
		Slug:       strings.TrimSpace(conv.Slug),
		Name:       strings.TrimSpace(conv.Name),
		HTMLURL:    htmlURL,
		InstallURL: installURL,
		ConfigDir:  configDir,
		EnvPath:    envPath,
		PrivateKey: pemPath,
		AppCreated: true,
	}, nil
}

func writeGHAppEnvFile(envPath, appID, instID, apiBase string) error {
	var buf bytes.Buffer
	buf.WriteString("# BorderSquirrel GitHub App configuration (0600; managed by bsq gh setup)\n")
	fmt.Fprintf(&buf, "%s=%s\n", bsq.EnvGHAppID, strings.TrimSpace(appID))
	if instID = strings.TrimSpace(instID); instID != "" {
		fmt.Fprintf(&buf, "%s=%s\n", bsq.EnvGHAppInstallationID, instID)
	}
	if trimmed := strings.TrimRight(strings.TrimSpace(apiBase), "/"); trimmed != "" && trimmed != defaultGHAPIBaseURL {
		fmt.Fprintf(&buf, "%s=%s\n", bsq.EnvGHAppAPIBaseURL, trimmed)
	}
	return writeSecureFile0600(envPath, buf.Bytes())
}

func writeSecureFile0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, 0o600)
}

func listAppInstallations(ctx context.Context, apiBase, appID string, rsaKey *rsa.PrivateKey, client *http.Client) ([]appInstallationSummary, error) {
	jwt, err := SignGHAppJWT(appID, rsaKey, time.Now())
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(apiBase, "/") + "/app/installations"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build installations request: %w", err)
	}
	setGHHeaders(req, jwt, true)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list GitHub App installations: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read installations response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub /app/installations returned HTTP %d", resp.StatusCode)
	}
	var installs []appInstallationSummary
	if err := json.Unmarshal(body, &installs); err != nil {
		return nil, fmt.Errorf("decode installations response: %w", err)
	}
	return installs, nil
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func openBrowserURL(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}

func printSetupNextSteps(w io.Writer, res SetupResult) {
	fmt.Fprintf(w, "\nCreated GitHub App %s (App ID %s).\n", cmp.Or(res.Name, "BorderSquirrel"), res.AppID)
	fmt.Fprintf(w, "Saved 0600 credentials to %s\n", res.ConfigDir)
	fmt.Fprintln(w, "\nNext steps:")
	if res.InstallURL != "" {
		fmt.Fprintf(w, "  1. Install the App on your chosen repositories:\n     %s\n", res.InstallURL)
	} else {
		fmt.Fprintln(w, "  1. Install the App on your chosen repositories in GitHub App settings.")
	}
	fmt.Fprintf(w, "  2. Run 'bsq gh setup --verify' to auto-discover your installation ID (or set %s in %s).\n", bsq.EnvGHAppInstallationID, res.EnvPath)
	fmt.Fprintln(w, "  3. Verify with 'bsq gh api rate_limit' and 'bsq doctor'.")
}

func renderManifestFormHTML(actionURL, manifestJSON, state string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>BorderSquirrel GitHub App Setup</title></head>
<body>
  <p>Redirecting to GitHub to create your BorderSquirrel GitHub App…</p>
  <form id="manifest-form" method="post" action="%s">
    <input type="hidden" name="manifest" value="%s">
    <input type="hidden" name="state" value="%s">
    <noscript><button type="submit">Continue to GitHub</button></noscript>
  </form>
  <script>document.getElementById("manifest-form").submit();</script>
</body>
</html>
`, html.EscapeString(actionURL), html.EscapeString(manifestJSON), html.EscapeString(state))
}

func renderCallbackSuccessHTML(res SetupResult) string {
	installLink := ""
	if res.InstallURL != "" {
		escaped := html.EscapeString(res.InstallURL)
		installLink = fmt.Sprintf(`<p>Next: <a href="%s" target="_blank" rel="noopener">Install the App on your chosen repositories</a>, then return to your terminal and run <code>bsq gh setup --verify</code>.</p>`, escaped)
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>BorderSquirrel GitHub App Created</title></head>
<body>
  <h1>GitHub App Created</h1>
  <p>App <strong>%s</strong> (ID <code>%s</code>) was saved with <code>0600</code> permissions.</p>
  %s
  <p>You may close this tab and return to your terminal.</p>
</body>
</html>
`, html.EscapeString(cmp.Or(res.Name, "BorderSquirrel")), html.EscapeString(res.AppID), installLink)
}

func renderCallbackErrorHTML(msg string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>BorderSquirrel Setup Error</title></head>
<body>
  <h1>GitHub App Setup Failed</h1>
  <p>%s</p>
  <p>Return to your terminal to inspect the error and retry <code>bsq gh setup</code>.</p>
</body>
</html>
`, html.EscapeString(msg))
}
