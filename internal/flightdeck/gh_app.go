package flightdeck

import (
	"bytes"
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
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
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
// with iat set 60s in the past (clock skew tolerance) and exp 9m in the future.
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

	header := struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{
		Alg: "RS256",
		Typ: "JWT",
	}
	claims := struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{
		Iat: now.Add(-60 * time.Second).Unix(),
		Exp: now.Add(9 * time.Minute).Unix(),
		Iss: appID,
	}

	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("marshal JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(claims)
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

// MintGHInstallationToken exchanges a signed GitHub App JWT for a 1-hour
// installation access token scoped to req.
func MintGHInstallationToken(ctx context.Context, cfg GHAppConfig, req GHAppTokenRequest) (GHInstallationToken, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	appID := strings.TrimSpace(cfg.AppID)
	if appID == "" {
		return GHInstallationToken{}, errors.New("AppID is required")
	}
	instID := strings.TrimSpace(cfg.InstallationID)
	if instID == "" {
		return GHInstallationToken{}, errors.New("InstallationID is required")
	}

	pemBytes, err := loadGHAppPrivateKeyPEM(cfg)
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

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultGHAPIBaseURL
	}
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", baseURL, instID)

	reqBody, err := json.Marshal(req)
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("marshal token request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return GHInstallationToken{}, fmt.Errorf("build HTTP request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+jwt)
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	httpReq.Header.Set("Content-Type", "application/json")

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
		msg := strings.TrimSpace(string(respBytes))
		if len(msg) > 256 {
			msg = msg[:256] + "..."
		}
		return GHInstallationToken{}, fmt.Errorf("GitHub App token mint failed with HTTP %d: %s", resp.StatusCode, msg)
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

func loadGHAppPrivateKeyPEM(cfg GHAppConfig) ([]byte, error) {
	if len(cfg.PrivateKeyPEM) > 0 {
		return cfg.PrivateKeyPEM, nil
	}
	path := strings.TrimSpace(cfg.PrivateKeyPath)
	if path == "" {
		return nil, errors.New("either PrivateKeyPEM or PrivateKeyPath is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat private key %s: %w", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("private key %s has overly permissive mode %04o (require 0600)", path, perm)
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

	tok := GHInstallationToken{
		Token:       raw.Token,
		ExpiresAt:   raw.ExpiresAt,
		Permissions: raw.Permissions,
	}
	if len(raw.Repositories) > 0 && string(raw.Repositories) != "null" {
		var names []string
		if err := json.Unmarshal(raw.Repositories, &names); err == nil {
			tok.Repositories = names
		} else {
			var objs []struct {
				Name     string `json:"name"`
				FullName string `json:"full_name"`
			}
			if err := json.Unmarshal(raw.Repositories, &objs); err == nil {
				for _, o := range objs {
					if o.Name != "" {
						tok.Repositories = append(tok.Repositories, o.Name)
					} else if o.FullName != "" {
						tok.Repositories = append(tok.Repositories, o.FullName)
					}
				}
			}
		}
	}
	return tok, nil
}

// RolePermissions returns the least-privilege GitHub App permissions map for a FlightDeck role.
func RolePermissions(role string) map[string]string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "builder", "cto":
		return map[string]string{
			"contents":      "write",
			"pull_requests": "write",
			"checks":        "read",
			"statuses":      "read",
		}
	case "critic":
		return map[string]string{
			"contents":      "read",
			"pull_requests": "read",
			"checks":        "read",
		}
	case "pm":
		return map[string]string{
			"issues":        "write",
			"pull_requests": "read",
			"contents":      "read",
		}
	case "cos":
		return map[string]string{
			"pull_requests": "read",
			"contents":      "read",
			"issues":        "read",
		}
	case "watch":
		return map[string]string{
			"contents":      "read",
			"pull_requests": "write",
			"issues":        "write",
			"checks":        "read",
			"statuses":      "read",
		}
	case "mq":
		return map[string]string{
			"contents":      "write",
			"pull_requests": "write",
			"checks":        "read",
			"statuses":      "read",
		}
	default:
		return nil
	}
}

const ghAppTokenRefreshWindow = 5 * time.Minute

// TokenProvider supplies a bearer token for GitHub REST API requests.
type TokenProvider interface {
	Token(ctx context.Context) (string, error)
}

// StaticTokenProvider is a fixed-token TokenProvider (primarily for tests).
type StaticTokenProvider struct {
	Bearer string
}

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
	return &GHAppTokenSource{
		cfg:   cfg,
		cache: make(map[string]GHInstallationToken),
		mint:  MintGHInstallationToken,
	}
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
	now := nowFn()
	if cached, ok := s.cache[key]; ok && cached.Token != "" && cached.ExpiresAt.After(now.Add(ghAppTokenRefreshWindow)) {
		return cached.Token, nil
	}

	mintFn := s.mint
	if mintFn == nil {
		mintFn = MintGHInstallationToken
	}
	tok, err := mintFn(ctx, s.cfg, GHAppTokenRequest{
		Repositories: repos,
		Permissions:  RolePermissions(normRole),
	})
	if err != nil {
		return "", err
	}
	s.cache[key] = tok
	return tok.Token, nil
}

// For returns a TokenProvider bound to role and repositories.
func (s *GHAppTokenSource) For(role string, repositories ...string) TokenProvider {
	repos := append([]string(nil), repositories...)
	return scopedTokenProvider{
		source: s,
		role:   role,
		repos:  repos,
	}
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
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// ResolveGHAppConfigDir returns the host-scoped directory containing github-app.env
// and github-app.pem: BSQ_GH_APP_CONFIG_DIR > $XDG_CONFIG_HOME/bsq > ~/.config/bsq.
func ResolveGHAppConfigDir(getenv func(string) string) string {
	get := resolveGetenv(getenv)
	if dir := strings.TrimSpace(LookupEnvDual(get, EnvGHAppConfigDir)); dir != "" {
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
// It returns (cfg, true, nil) when configured, (zero, false, nil) when unconfigured
// (allowing callers to fall back to the local gh CLI), or an error if partially
// configured or if file permissions are wider than 0600.
func ResolveGHAppConfig(_ string, getenv func(string) string) (GHAppConfig, bool, error) {
	get := resolveGetenv(getenv)
	configDir := ResolveGHAppConfigDir(get)

	envMap, err := loadSecureGHAppEnvFile(filepath.Join(configDir, "github-app.env"))
	if err != nil {
		return GHAppConfig{}, false, err
	}

	appID := firstNonEmpty(
		LookupEnvDual(get, EnvGHAppID),
		envMap[EnvGHAppID],
		envMap["GITHUB_APP_ID"],
		envMap["APP_ID"],
	)
	instID := firstNonEmpty(
		LookupEnvDual(get, EnvGHAppInstallationID),
		envMap[EnvGHAppInstallationID],
		envMap["GITHUB_APP_INSTALLATION_ID"],
		envMap["INSTALLATION_ID"],
	)
	explicitKey := firstNonEmpty(
		LookupEnvDual(get, EnvGHAppPrivateKeyPath),
		envMap[EnvGHAppPrivateKeyPath],
		envMap["GITHUB_APP_PRIVATE_KEY_PATH"],
		envMap["PRIVATE_KEY_PATH"],
	)
	baseURL := firstNonEmpty(
		LookupEnvDual(get, EnvGHAppAPIBaseURL),
		envMap[EnvGHAppAPIBaseURL],
		envMap["GITHUB_APP_API_BASE_URL"],
		envMap["API_BASE_URL"],
		defaultGHAPIBaseURL,
	)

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
			candidate := filepath.Join(configDir, keyPath)
			if _, statErr := os.Stat(candidate); statErr == nil {
				keyPath = candidate
			}
		}
	} else {
		sibling := filepath.Join(configDir, "github-app.pem")
		if _, statErr := os.Stat(sibling); statErr == nil {
			keyPath = sibling
		}
	}

	if keyPath == "" {
		return GHAppConfig{}, false, fmt.Errorf("GitHub App partially configured: missing private key (set %s or place 0600 github-app.pem in %s)", EnvGHAppPrivateKeyPath, configDir)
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
	info, err := os.Stat(envPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat GitHub App env file %s: %w", envPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("GitHub App env file %s is a directory, expected a 0600 file", envPath)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("GitHub App env file %s has overly permissive mode %04o; run: chmod 0600 %s", envPath, perm, envPath)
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
		eqIdx := strings.IndexByte(line, '=')
		if eqIdx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eqIdx])
		v := strings.TrimSpace(line[eqIdx+1:])
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out, nil
}

func expandHomePrefix(path string, get func(string) string) string {
	path = strings.TrimSpace(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		home := strings.TrimSpace(get("HOME"))
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
