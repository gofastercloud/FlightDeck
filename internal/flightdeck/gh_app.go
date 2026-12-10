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
	"strings"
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
	default:
		return nil
	}
}
