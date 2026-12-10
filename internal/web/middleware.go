package web

import (
	"context"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Identity represents the authenticated (or loopback local) caller extracted
// from request headers by an IdentityResolver.
type Identity struct {
	Login  string `json:"login"`
	Name   string `json:"name,omitempty"`
	Source string `json:"source"`
}

// IdentityResolver extracts caller identity from an HTTP request.
type IdentityResolver interface {
	Resolve(r *http.Request) Identity
}

// TailscaleHeaderIdentity extracts Tailscale Serve identity headers
// (Tailscale-User-Login / Tailscale-User-Name) when present, falling back to
// a local loopback identity.
type TailscaleHeaderIdentity struct{}

// Resolve implements IdentityResolver.
func (TailscaleHeaderIdentity) Resolve(r *http.Request) Identity {
	login := strings.TrimSpace(r.Header.Get("Tailscale-User-Login"))
	name := strings.TrimSpace(r.Header.Get("Tailscale-User-Name"))
	if login != "" {
		return Identity{
			Login:  login,
			Name:   name,
			Source: "tailscale",
		}
	}
	return Identity{
		Login:  "local",
		Name:   "Local Operator",
		Source: "loopback",
	}
}

type identityContextKey struct{}

// ContextWithIdentity attaches id to ctx.
func ContextWithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityContextKey{}, id)
}

// IdentityFromContext retrieves the Identity attached by HardeningMiddleware.
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityContextKey{}).(Identity)
	return id, ok
}

// IsLoopbackAddr verifies that addr (host:port or host) resolves/parses as a
// loopback address (127.0.0.1, ::1, or localhost).
func IsLoopbackAddr(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	} else {
		// Handle bare IPv6 in brackets like "[::1]".
		host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// isAllowedHost checks whether the HTTP Host header is strictly one of
// 127.0.0.1, localhost, [::1], or *.ts.net (with optional valid port), rejecting
// trailing dots, empty hosts, and arbitrary domains (DNS rebinding guard).
func isAllowedHost(rawHost string) bool {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return false
	}
	host := rawHost
	if strings.HasPrefix(rawHost, "[") {
		// IPv6 literal, possibly with port.
		if h, p, err := net.SplitHostPort(rawHost); err == nil {
			if !isValidPort(p) {
				return false
			}
			host = h
		} else {
			host = strings.TrimPrefix(strings.TrimSuffix(rawHost, "]"), "[")
		}
	} else if strings.Contains(rawHost, ":") {
		h, p, err := net.SplitHostPort(rawHost)
		if err != nil || !isValidPort(p) {
			return false
		}
		host = h
	}

	if strings.HasSuffix(host, ".") {
		return false
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || lower == "127.0.0.1" || lower == "::1" {
		return true
	}
	if strings.HasSuffix(lower, ".ts.net") && len(lower) > len(".ts.net") {
		// Ensure no invalid characters or empty labels.
		labels := strings.Split(lower, ".")
		for _, lbl := range labels {
			if lbl == "" {
				return false
			}
		}
		return true
	}
	return false
}

func isValidPort(p string) bool {
	if p == "" {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// isAllowedOrigin validates the Origin header against loopback HTTP(S) origins
// and Tailscale HTTPS origins.
func isAllowedOrigin(rawOrigin string) bool {
	u, err := url.Parse(strings.TrimSpace(rawOrigin))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	hostname := strings.ToLower(u.Hostname())
	if strings.HasSuffix(hostname, ".") {
		return false
	}
	if port := u.Port(); port != "" && !isValidPort(port) {
		return false
	}
	if hostname == "127.0.0.1" || hostname == "localhost" || hostname == "::1" {
		return true
	}
	if scheme == "https" && strings.HasSuffix(hostname, ".ts.net") && len(hostname) > len(".ts.net") {
		labels := strings.Split(hostname, ".")
		for _, lbl := range labels {
			if lbl == "" {
				return false
			}
		}
		return true
	}
	return false
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// HardeningMiddleware enforces DNS-rebinding Host validation, CSRF Origin
// validation, strict application/json Content-Type on mutating methods,
// security headers, and caller identity resolution.
func HardeningMiddleware(resolver IdentityResolver, next http.Handler) http.Handler {
	if resolver == nil {
		resolver = TailscaleHeaderIdentity{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Security headers on every response.
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		if !isAllowedHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}

		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !isAllowedOrigin(origin) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}

		if isMutatingMethod(r.Method) {
			ct := strings.TrimSpace(r.Header.Get("Content-Type"))
			mediaType, _, err := mime.ParseMediaType(ct)
			if err != nil || mediaType != "application/json" {
				http.Error(w, "content-type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
		}

		id := resolver.Resolve(r)
		ctx := ContextWithIdentity(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// AuthMiddleware authenticates incoming requests using auth (defaulting to
// NoopAuthenticator when nil) and attaches the resolved Principal to the request
// context. Public health and non-API static endpoints remain reachable even
// when a strict Authenticator returns an error.
func AuthMiddleware(auth Authenticator, next http.Handler) http.Handler {
	if auth == nil {
		auth = NoopAuthenticator{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := auth.Authenticate(r)
		if err != nil {
			if isPublicAuthExemptPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			writeErrorJSON(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ctx := WithPrincipal(r.Context(), p)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isPublicAuthExemptPath(path string) bool {
	if path == "/api/v1/health" {
		return true
	}
	return path != "/api" && !strings.HasPrefix(path, "/api/")
}
