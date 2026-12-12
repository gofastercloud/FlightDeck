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
// reverse-proxy / Tailscale deployments.
type Principal struct {
	OrgID  string   `json:"org_id"` // "local" in OSS
	UserID string   `json:"user_id"`
	Email  string   `json:"email,omitempty"`
	Roles  []string `json:"roles,omitempty"`
	Groups []string `json:"groups,omitempty"`
}

// EffectiveOrgID returns the canonical organisation identifier, falling back
// to "local" for OSS local deployments.
func (p Principal) EffectiveOrgID() string {
	if v := strings.TrimSpace(p.OrgID); v != "" {
		return v
	}
	return "local"
}

// ApprovedByTrailer formats a sanitised value suitable for the BSQ-Approved-By
// git commit trailer, stripping CR, LF, and ASCII control characters to
// prevent trailer/header injection.
func (p Principal) ApprovedByTrailer() string {
	user := sanitiseControlChars(p.UserID)
	email := sanitiseControlChars(p.Email)
	org := sanitiseControlChars(p.EffectiveOrgID())

	switch {
	case user != "" && email != "" && user != email:
		return user + " <" + email + ">"
	case email != "":
		return email + " (org=" + org + ")"
	case user != "":
		return user + " (org=" + org + ")"
	default:
		return ""
	}
}

func sanitiseControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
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
		OrgID:  "local",
		UserID: "local-operator",
		Roles:  []string{"owner"},
	}, nil
}

// TailscaleWhoIsAuth authenticates requests using Tailscale Serve identity
// headers (Tailscale-User-Login and optionally Tailscale-User-Name). It should
// only be configured when the server sits behind a trusted Tailscale proxy.
type TailscaleWhoIsAuth struct {
	// OrgID sets Principal.OrgID (defaults to "local" when empty).
	OrgID string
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
	orgID := strings.TrimSpace(a.OrgID)
	if orgID == "" {
		orgID = "local"
	}
	email := strings.TrimSpace(r.Header.Get("Tailscale-User-Email"))
	if email == "" && strings.Contains(login, "@") {
		email = login
	}
	return Principal{
		OrgID:  orgID,
		UserID: login,
		Email:  email,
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
