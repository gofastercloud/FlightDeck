package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// ErrUnauthenticated is returned by strict Authenticator implementations when
// a request lacks valid authentication credentials.
var ErrUnauthenticated = errors.New("unauthenticated")

// Principal represents an authenticated caller across local, Tailscale, or
// cloud-hosted deployments.
type Principal struct {
	TenantID string `json:"tenant_id"` // "local" in OSS
	UserID   string `json:"user_id"`   // "local-operator" or Tailscale-User-Login or Cloud JWT sub
}

// Authenticator extracts and verifies the Principal for an HTTP request.
type Authenticator interface {
	Authenticate(r *http.Request) (Principal, error)
}

// NoopAuthenticator is the default OSS authenticator. It requires no login
// credentials and maps every request to the local operator principal.
type NoopAuthenticator struct{}

// Authenticate implements Authenticator.
func (NoopAuthenticator) Authenticate(_ *http.Request) (Principal, error) {
	return Principal{
		TenantID: "local",
		UserID:   "local-operator",
	}, nil
}

// TailscaleWhoIsAuth authenticates requests using Tailscale Serve identity
// headers (Tailscale-User-Login and optionally Tailscale-User-Name). It should
// only be configured when the server sits behind a trusted Tailscale proxy.
type TailscaleWhoIsAuth struct {
	// TenantID sets Principal.TenantID (defaults to "local" when empty).
	TenantID string
	// TenantPrefix optionally requires Tailscale-User-Login to start with this
	// prefix when non-empty.
	TenantPrefix string
	// RequireUserName, when true, also requires Tailscale-User-Name to be
	// present and non-blank.
	RequireUserName bool
}

// Authenticate implements Authenticator.
func (a TailscaleWhoIsAuth) Authenticate(r *http.Request) (Principal, error) {
	if r == nil {
		return Principal{}, ErrUnauthenticated
	}
	login := strings.TrimSpace(r.Header.Get("Tailscale-User-Login"))
	if login == "" {
		return Principal{}, ErrUnauthenticated
	}
	if a.RequireUserName && strings.TrimSpace(r.Header.Get("Tailscale-User-Name")) == "" {
		return Principal{}, ErrUnauthenticated
	}
	if a.TenantPrefix != "" && !strings.HasPrefix(login, a.TenantPrefix) {
		return Principal{}, ErrUnauthenticated
	}
	tenant := strings.TrimSpace(a.TenantID)
	if tenant == "" {
		tenant = "local"
	}
	return Principal{
		TenantID: tenant,
		UserID:   login,
	}, nil
}

type principalContextKey struct{}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the Principal attached by AuthMiddleware.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}
