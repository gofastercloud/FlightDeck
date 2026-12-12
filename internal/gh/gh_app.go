package gh

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const defaultGHAPIBaseURL = "https://api.github.com"

// GHAppConfig configures GitHub App JWT signing and 1-hour installation token minting.
type GHAppConfig struct {
	AppID          string
	InstallationID string
	PrivateKeyPath string // host-scoped .pem path (0600); never inside repo or rex --env
	PrivateKeyPEM  []byte // optional in-memory PEM (takes precedence if set)
	APIBaseURL     string // defaults to "https://api.github.com"
	HTTPClient     *http.Client
	Now            func() time.Time
}

// GHAppTokenRequest scopes a minted GitHub App installation token.
type GHAppTokenRequest struct {
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions,omitempty"`
}

// GHInstallationToken holds a minted short-lived GitHub App installation token.
type GHInstallationToken struct {
	Token        string            `json:"token"`
	ExpiresAt    time.Time         `json:"expires_at"`
	Permissions  map[string]string `json:"permissions,omitempty"`
	Repositories []string          `json:"repositories,omitempty"`
}

// ParseRSAPrivateKeyPEM parses a PKCS#1 ("RSA PRIVATE KEY") or PKCS#8 ("PRIVATE KEY")
// PEM-encoded RSA private key, rejecting non-RSA or corrupt keys.
func ParseRSAPrivateKeyPEM(pemBytes []byte) (*rsa.PrivateKey, error) {
	if len(bytes.TrimSpace(pemBytes)) == 0 {
		return nil, errors.New("empty PEM data")
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PKCS#1 RSA private key: %w", err)
		}
		return key, nil
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PKCS#8 private key: %w", err)
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("PKCS#8 private key has type %T, want *rsa.PrivateKey", parsed)
		}
		return rsaKey, nil
	default:
		return nil, fmt.Errorf("unsupported PEM block type %q", block.Type)
	}
}

// SignGHAppJWT signs a short-lived RS256 JWT for GitHub App authentication
// with iat set 60s in the past and exp 9m in the future.
func SignGHAppJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return "", errors.New("appID is required")
	}
	if key == nil {
		return "", errors.New("RSA private key is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	headerJSON, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{"RS256", "JWT"})
	if err != nil {
		return "", fmt.Errorf("marshal JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{now.Add(-60 * time.Second).Unix(), now.Add(9 * time.Minute).Unix(), appID})
	if err != nil {
		return "", fmt.Errorf("marshal JWT claims: %w", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("sign RS256 JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// MintGHInstallationToken exchanges a signed GitHub App JWT for a 1-hour installation access token.
func MintGHInstallationToken(ctx context.Context, cfg GHAppConfig, req GHAppTokenRequest) (GHInstallationToken, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	appID, instID := strings.TrimSpace(cfg.AppID), strings.TrimSpace(cfg.InstallationID)
	if appID == "" {
		return GHInstallationToken{}, errors.New("AppID is required")
	}
	if instID == "" {
		return GHInstallationToken{}, errors.New("InstallationID is required")
	}
	pemBytes, err := LoadGHAppPrivateKeyPEM(cfg)
	if err != nil {
		return GHInstallationToken{}, err
	}
	key, err := ParseRSAPrivateKeyPEM(pemBytes)
	if err != nil {
		return GHInstallationToken{}, err
	}
	now := time.Now()
	if cfg.Now != nil {
		now = cfg.Now()
	}
	jwt, err := SignGHAppJWT(appID, key, now)
	if err != nil {
		return GHInstallationToken{}, err
	}

	baseURL := cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/"), defaultGHAPIBaseURL)
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", baseURL, instID)
	reqBody, err := json.Marshal(req)
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("marshal token request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("build HTTP request: %w", err)
	}
	setGHHeaders(httpReq, jwt, true)

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("request installation token: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("read installation token response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated {
		return GHInstallationToken{}, fmt.Errorf("GitHub App token mint failed with HTTP %d: %s", resp.StatusCode, truncateGHMsg(string(respBytes)))
	}
	tok, err := decodeGHInstallationToken(respBytes)
	if err != nil {
		return GHInstallationToken{}, err
	}
	if tok.Token == "" {
		return GHInstallationToken{}, errors.New("GitHub App token response contained empty token")
	}
	return tok, nil
}

// LoadGHAppPrivateKeyPEM reads and validates the configured GitHub App private key PEM.
func LoadGHAppPrivateKeyPEM(cfg GHAppConfig) ([]byte, error) {
	if len(cfg.PrivateKeyPEM) > 0 {
		return cfg.PrivateKeyPEM, nil
	}
	path := strings.TrimSpace(cfg.PrivateKeyPath)
	if path == "" {
		return nil, errors.New("either PrivateKeyPEM or PrivateKeyPath is required")
	}
	if err := verifyStrict0600File(path, "private key"); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read private key %s: %w", path, err)
	}
	return data, nil
}

func decodeGHInstallationToken(data []byte) (GHInstallationToken, error) {
	var raw struct {
		Token        string            `json:"token"`
		ExpiresAt    time.Time         `json:"expires_at"`
		Permissions  map[string]string `json:"permissions,omitempty"`
		Repositories json.RawMessage   `json:"repositories,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return GHInstallationToken{}, fmt.Errorf("decode installation token response: %w", err)
	}
	tok := GHInstallationToken{Token: raw.Token, ExpiresAt: raw.ExpiresAt, Permissions: raw.Permissions}
	if len(raw.Repositories) > 0 && string(raw.Repositories) != "null" {
		var names []string
		if json.Unmarshal(raw.Repositories, &names) == nil {
			tok.Repositories = names
		} else {
			var objs []struct {
				Name     string `json:"name"`
				FullName string `json:"full_name"`
			}
			if json.Unmarshal(raw.Repositories, &objs) == nil {
				for _, o := range objs {
					if n := bsq.FirstNonEmpty(o.Name, o.FullName); n != "" {
						tok.Repositories = append(tok.Repositories, n)
					}
				}
			}
		}
	}
	return tok, nil
}

var rolePermissionsTable = map[string]map[string]string{
	"builder": {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
	"cto":     {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
	"mq":      {"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"},
	"critic":  {"contents": "read", "pull_requests": "read", "checks": "read"},
	"pm":      {"issues": "write", "pull_requests": "read", "contents": "read"},
	"cos":     {"pull_requests": "read", "contents": "read", "issues": "read"},
	"watch":   {"contents": "read", "pull_requests": "write", "issues": "write", "checks": "read", "statuses": "read"},
}

// RolePermissions returns the least-privilege GitHub App permissions map for a FlightDeck role.
func RolePermissions(role string) map[string]string {
	return maps.Clone(rolePermissionsTable[strings.ToLower(strings.TrimSpace(role))])
}

const ghAppTokenRefreshWindow = 5 * time.Minute

// TokenProvider supplies a bearer token for GitHub REST API requests.
type TokenProvider interface {
	Token(ctx context.Context) (string, error)
}

// StaticTokenProvider is a fixed-token TokenProvider (primarily for tests).
type StaticTokenProvider struct{ Bearer string }

// Token returns the configured static bearer token.
func (p StaticTokenProvider) Token(context.Context) (string, error) {
	if strings.TrimSpace(p.Bearer) == "" {
		return "", errors.New("static token is empty")
	}
	return p.Bearer, nil
}

// GHAppTokenSource caches minted 1-hour GitHub App installation tokens per
// (role, repositories) and refreshes them automatically within 5 minutes of expiry.
type GHAppTokenSource struct {
	cfg   GHAppConfig
	mu    sync.Mutex
	cache map[string]GHInstallationToken
	mint  func(ctx context.Context, cfg GHAppConfig, req GHAppTokenRequest) (GHInstallationToken, error)
}

// NewGHAppTokenSource constructs a thread-safe token source for cfg.
func NewGHAppTokenSource(cfg GHAppConfig) *GHAppTokenSource {
	return &GHAppTokenSource{cfg: cfg, cache: make(map[string]GHInstallationToken), mint: MintGHInstallationToken}
}

// TokenFor returns a cached or freshly minted installation token scoped to role and repositories.
func (s *GHAppTokenSource) TokenFor(ctx context.Context, role string, repositories ...string) (string, error) {
	if s == nil {
		return "", errors.New("GHAppTokenSource is nil")
	}
	normRole := strings.ToLower(strings.TrimSpace(role))
	repos := normaliseRepoList(repositories)
	key := normRole + "\x00" + strings.Join(repos, "\x00")
	nowFn := s.cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = make(map[string]GHInstallationToken)
	}
	if cached, ok := s.cache[key]; ok && cached.Token != "" && cached.ExpiresAt.After(nowFn().Add(ghAppTokenRefreshWindow)) {
		return cached.Token, nil
	}
	mintFn := s.mint
	if mintFn == nil {
		mintFn = MintGHInstallationToken
	}
	tok, err := mintFn(ctx, s.cfg, GHAppTokenRequest{Repositories: repos, Permissions: RolePermissions(normRole)})
	if err != nil {
		return "", err
	}
	s.cache[key] = tok
	return tok.Token, nil
}

// For returns a TokenProvider bound to role and repositories.
func (s *GHAppTokenSource) For(role string, repositories ...string) TokenProvider {
	return scopedTokenProvider{source: s, role: role, repos: append([]string(nil), repositories...)}
}

type scopedTokenProvider struct {
	source *GHAppTokenSource
	role   string
	repos  []string
}

func (p scopedTokenProvider) Token(ctx context.Context) (string, error) {
	return p.source.TokenFor(ctx, p.role, p.repos...)
}

func normaliseRepoList(repositories []string) []string {
	if len(repositories) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(repositories))
	out := make([]string, 0, len(repositories))
	for _, r := range repositories {
		if r = strings.TrimSpace(r); r != "" {
			if _, ok := seen[r]; !ok {
				seen[r] = struct{}{}
				out = append(out, r)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ResolveGHAppConfigDir returns the host-scoped directory containing github-app.env
// and github-app.pem: BSQ_GH_APP_CONFIG_DIR > $XDG_CONFIG_HOME/bsq > ~/.config/bsq.
func ResolveGHAppConfigDir(getenv func(string) string) string {
	get := bsq.ResolveGetenv(getenv)
	if dir := strings.TrimSpace(bsq.LookupEnv(get, bsq.EnvGHAppConfigDir)); dir != "" {
		return expandHomePrefix(dir, get)
	}
	if xdg := strings.TrimSpace(get("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(expandHomePrefix(xdg, get), "bsq")
	}
	if home := strings.TrimSpace(get("HOME")); home != "" {
		return filepath.Join(home, ".config", "bsq")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "bsq")
	}
	return filepath.Join(".config", "bsq")
}

// ResolveGHAppConfig resolves host-scoped GitHub App configuration from environment
// variables and <configDir>/github-app.env + <configDir>/github-app.pem.
func ResolveGHAppConfig(_ string, getenv func(string) string) (GHAppConfig, bool, error) {
	get := bsq.ResolveGetenv(getenv)
	configDir := ResolveGHAppConfigDir(get)
	envMap, err := loadSecureGHAppEnvFile(filepath.Join(configDir, "github-app.env"))
	if err != nil {
		return GHAppConfig{}, false, err
	}

	resolveField := func(primary, k2, k3 string) string {
		return bsq.FirstNonEmpty(bsq.LookupEnv(get, primary), envMap[primary], envMap[k2], envMap[k3])
	}
	appID := resolveField(bsq.EnvGHAppID, "GITHUB_APP_ID", "APP_ID")
	instID := resolveField(bsq.EnvGHAppInstallationID, "GITHUB_APP_INSTALLATION_ID", "INSTALLATION_ID")
	explicitKey := resolveField(bsq.EnvGHAppPrivateKeyPath, "GITHUB_APP_PRIVATE_KEY_PATH", "PRIVATE_KEY_PATH")
	baseURL := cmp.Or(resolveField(bsq.EnvGHAppAPIBaseURL, "GITHUB_APP_API_BASE_URL", "API_BASE_URL"), defaultGHAPIBaseURL)

	if appID == "" && instID == "" && explicitKey == "" {
		return GHAppConfig{}, false, nil
	}
	if appID == "" {
		return GHAppConfig{}, false, errors.New("GitHub App partially configured: missing App ID (set BSQ_GH_APP_ID or APP_ID in github-app.env)")
	}
	if instID == "" {
		return GHAppConfig{}, false, errors.New("GitHub App partially configured: missing Installation ID (set BSQ_GH_APP_INSTALLATION_ID or INSTALLATION_ID in github-app.env)")
	}

	keyPath := explicitKey
	if keyPath != "" {
		keyPath = expandHomePrefix(keyPath, get)
		if !filepath.IsAbs(keyPath) {
			if candidate := filepath.Join(configDir, keyPath); fileExists(candidate) {
				keyPath = candidate
			}
		}
	} else if sibling := filepath.Join(configDir, "github-app.pem"); fileExists(sibling) {
		keyPath = sibling
	}

	if keyPath == "" {
		return GHAppConfig{}, false, fmt.Errorf("GitHub App partially configured: missing private key (set %s or place 0600 github-app.pem in %s)", bsq.EnvGHAppPrivateKeyPath, configDir)
	}
	if err := verifyStrict0600File(keyPath, "private key"); err != nil {
		return GHAppConfig{}, false, err
	}
	return GHAppConfig{
		AppID:          appID,
		InstallationID: instID,
		PrivateKeyPath: keyPath,
		APIBaseURL:     strings.TrimRight(baseURL, "/"),
	}, true, nil
}

func verifyStrict0600File(path, label string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat GitHub App %s %s: %w", label, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("GitHub App %s %s is a directory, expected a 0600 file", label, path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("GitHub App %s %s has overly permissive mode %04o; run: chmod 0600 %s", label, path, perm, path)
	}
	return nil
}

func loadSecureGHAppEnvFile(envPath string) (map[string]string, error) {
	if err := verifyStrict0600File(envPath, "env file"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return nil, fmt.Errorf("read GitHub App env file %s: %w", envPath, err)
	}
	out := make(map[string]string)
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) == "" {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = strings.TrimSpace(v[1 : len(v)-1])
		}
		if v != "" {
			out[k] = v
		}
	}
	return out, nil
}

func expandHomePrefix(path string, get func(string) string) string {
	path = strings.TrimSpace(path)
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home := strings.TrimSpace(get("HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
