package gh

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// GHAppRoleTokenSource mints or retrieves a cached GitHub App installation token
// scoped to a FlightDeck role and optional repository names.
type GHAppRoleTokenSource interface {
	TokenFor(ctx context.Context, role string, repositories ...string) (string, error)
}

// GHExecOptions configures GitHub App environment injection and `gh` execution.
type GHExecOptions struct {
	Workdir     string
	Role        string
	Repos       []string
	BaseEnv     []string
	Getenv      func(string) string
	GHBin       string
	TokenSource GHAppRoleTokenSource
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
}

// GitCredentialOptions configures the `bsq git-credential` helper.
type GitCredentialOptions struct {
	Workdir     string
	Role        string
	BaseEnv     []string
	Getenv      func(string) string
	TokenSource GHAppRoleTokenSource
}

type ghAppTokenSourceCacheKey struct {
	appID, installationID, privateKeyPath, apiBaseURL string
}

var (
	ghAppTokenSourceCacheMu sync.Mutex
	ghAppTokenSourceCache   = make(map[ghAppTokenSourceCacheKey]*GHAppTokenSource)
)

// SharedGHAppTokenSource returns a process-wide cached *GHAppTokenSource when
// a host-scoped GitHub App is configured.
func SharedGHAppTokenSource(getenv func(string) string) (*GHAppTokenSource, bool, error) {
	cfg, configured, err := ResolveGHAppConfig("", getenv)
	if err != nil || !configured {
		return nil, configured, err
	}
	key := ghAppTokenSourceCacheKey{cfg.AppID, cfg.InstallationID, cfg.PrivateKeyPath, cfg.APIBaseURL}
	ghAppTokenSourceCacheMu.Lock()
	defer ghAppTokenSourceCacheMu.Unlock()
	if cached := ghAppTokenSourceCache[key]; cached != nil {
		return cached, true, nil
	}
	src := NewGHAppTokenSource(cfg)
	ghAppTokenSourceCache[key] = src
	return src, true, nil
}

func resolveGHTokenSource(explicit GHAppRoleTokenSource, baseEnv []string, getenv func(string) string) (GHAppRoleTokenSource, bool, error) {
	if explicit != nil {
		return explicit, true, nil
	}
	return SharedGHAppTokenSource(envLookupFrom(baseEnv, getenv))
}

func mintScopedGHToken(ctx context.Context, src GHAppRoleTokenSource, role string, repos []string) (string, error) {
	token, err := src.TokenFor(ctx, strings.TrimSpace(role), repos...)
	if err != nil {
		return "", fmt.Errorf("mint GitHub App token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return "", errors.New("mint GitHub App token: received empty token")
	}
	return token, nil
}

// GHCommandEnv resolves the child process environment for executing `gh`.
func GHCommandEnv(ctx context.Context, opts GHExecOptions) ([]string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	baseEnv := opts.BaseEnv
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	tokenSource, configured, err := resolveGHTokenSource(opts.TokenSource, opts.BaseEnv, opts.Getenv)
	if err != nil || !configured {
		return append([]string(nil), baseEnv...), false, err
	}

	repos := normaliseGHRepoNames(opts.Repos)
	if len(repos) == 0 {
		if _, repo, err := bsq.ResolveGitHubRepo(opts.Workdir); err == nil && repo != "" {
			repos = []string{repo}
		}
	}
	token, err := mintScopedGHToken(ctx, tokenSource, opts.Role, repos)
	if err != nil {
		return nil, true, err
	}
	return applyGHTokenEnv(baseEnv, token), true, nil
}

// NewGHCommand constructs an *exec.Cmd for `gh <args...>` with GitHub App environment injection.
func NewGHCommand(ctx context.Context, opts GHExecOptions, args ...string) (*exec.Cmd, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	execOpts := opts
	if len(execOpts.Repos) == 0 {
		execOpts.Repos = extractGHRepoFlags(args)
	}
	env, _, err := GHCommandEnv(ctx, execOpts)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, cmp.Or(strings.TrimSpace(opts.GHBin), "gh"), args...)
	cmd.Env = env
	if wd := strings.TrimSpace(opts.Workdir); wd != "" {
		cmd.Dir = wd
	}
	return cmd, nil
}

// RunGHWrapper executes `gh <args...>` with stdin/stdout/stderr wired from opts.
func RunGHWrapper(ctx context.Context, opts GHExecOptions, args []string) (int, error) {
	cmd, err := NewGHCommand(ctx, opts, args...)
	if err != nil {
		return 1, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opts.Stdin, opts.Stdout, opts.Stderr
	if cmd.Stdin == nil {
		cmd.Stdin = os.Stdin
	}
	if cmd.Stdout == nil {
		cmd.Stdout = os.Stdout
	}
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

// RunGHOutput executes `gh <args...>` with GitHub App environment injection and returns stdout.
func RunGHOutput(ctx context.Context, opts GHExecOptions, args ...string) ([]byte, error) {
	cmd, err := NewGHCommand(ctx, opts, args...)
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, err
	}
	return out, nil
}

// RunGitCredential implements the standard Git credential helper protocol (`get`, `store`, `erase`).
func RunGitCredential(ctx context.Context, opts GitCredentialOptions, op string, stdin io.Reader, stdout io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "store", "erase":
		return nil
	case "get":
	default:
		return fmt.Errorf("unsupported git-credential operation %q (expected get, store, or erase)", op)
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	attrs, err := parseGitCredentialInput(stdin)
	if err != nil {
		return err
	}
	host := strings.ToLower(strings.TrimSpace(attrs["host"]))
	protocol := strings.ToLower(strings.TrimSpace(attrs["protocol"]))
	if host != "github.com" || (protocol != "" && protocol != "https") {
		return nil
	}
	tokenSource, configured, err := resolveGHTokenSource(opts.TokenSource, opts.BaseEnv, opts.Getenv)
	if err != nil || !configured {
		return err
	}
	var repos []string
	if repo := repoFromCredentialPath(attrs["path"]); repo != "" {
		repos = []string{repo}
	}
	token, err := mintScopedGHToken(ctx, tokenSource, opts.Role, repos)
	if err != nil {
		return err
	}
	if strings.ContainsAny(token, "\r\n") {
		return errors.New("minted GitHub App token contains invalid line-break characters")
	}
	_, err = fmt.Fprintf(stdout, "protocol=https\nhost=github.com\nusername=x-access-token\npassword=%s\n", token)
	return err
}

func parseGitCredentialInput(r io.Reader) (map[string]string, error) {
	attrs := make(map[string]string)
	br := bufio.NewReader(io.LimitReader(r, 64<<10))
	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read git credential input: %w", err)
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			key := strings.TrimSpace(k)
			if strings.ContainsAny(key, "\r\n") || strings.ContainsAny(v, "\r\n") {
				return nil, fmt.Errorf("invalid %q in git credential input: contains CR/LF", key)
			}
			attrs[key] = v
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return attrs, nil
}

func repoFromCredentialPath(path string) string {
	parts := strings.Split(strings.Trim(strings.TrimSpace(path), "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(parts[1]), ".git")
}

func extractGHRepoFlags(args []string) []string {
	var repos []string
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		arg, val := args[i], ""
		switch {
		case (arg == "-R" || arg == "--repo") && i+1 < len(args):
			val = args[i+1]
			i++
		case strings.HasPrefix(arg, "-R="):
			val = strings.TrimPrefix(arg, "-R=")
		case strings.HasPrefix(arg, "--repo="):
			val = strings.TrimPrefix(arg, "--repo=")
		}
		if name := normaliseGHRepoName(val); name != "" {
			repos = append(repos, name)
		}
	}
	return normaliseRepoList(repos)
}

func normaliseGHRepoNames(repos []string) []string {
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		if name := normaliseGHRepoName(r); name != "" {
			out = append(out, name)
		}
	}
	return normaliseRepoList(out)
}

func normaliseGHRepoName(raw string) string {
	s := strings.TrimSuffix(strings.Trim(strings.TrimSpace(raw), "/"), ".git")
	if s == "" {
		return ""
	}
	if _, repo, ok := strings.Cut(s, "/"); ok {
		return strings.TrimSpace(repo)
	}
	return s
}

func applyGHTokenEnv(baseEnv []string, token string) []string {
	out := make([]string, 0, len(baseEnv)+1)
	for _, entry := range baseEnv {
		if k, _, ok := strings.Cut(entry, "="); ok && (k == "GH_TOKEN" || k == "GITHUB_TOKEN") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "GH_TOKEN="+token)
}

func envLookupFrom(baseEnv []string, getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	if baseEnv != nil {
		envMap := make(map[string]string, len(baseEnv))
		for _, entry := range baseEnv {
			if k, v, ok := strings.Cut(entry, "="); ok {
				envMap[k] = v
			}
		}
		return func(key string) string { return envMap[key] }
	}
	return os.Getenv
}
