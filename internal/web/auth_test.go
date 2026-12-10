package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestNoopAuthenticator(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/fleet", nil)
	p, err := (NoopAuthenticator{}).Authenticate(req)
	if err != nil {
		t.Fatalf("NoopAuthenticator.Authenticate error: %v", err)
	}
	if p.TenantID != "local" || p.UserID != "local-operator" {
		t.Fatalf("unexpected principal: %+v", p)
	}
}

func TestTailscaleWhoIsAuth(t *testing.T) {
	auth := TailscaleWhoIsAuth{}

	// Missing header fails.
	req := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/api/v1/fleet", nil)
	if _, err := auth.Authenticate(req); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated for missing header, got %v", err)
	}

	// Blank header fails.
	req.Header.Set("Tailscale-User-Login", "   ")
	if _, err := auth.Authenticate(req); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated for blank header, got %v", err)
	}

	// Valid header succeeds with default tenant.
	req.Header.Set("Tailscale-User-Login", "dave@example.com")
	p, err := auth.Authenticate(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.TenantID != "local" || p.UserID != "dave@example.com" {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Strict options: TenantID, TenantPrefix, RequireUserName.
	strict := TailscaleWhoIsAuth{
		TenantID:        "acme",
		TenantPrefix:    "eng-",
		RequireUserName: true,
	}
	req2 := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/api/v1/fleet", nil)
	req2.Header.Set("Tailscale-User-Login", "eng-alice@example.com")
	if _, err := strict.Authenticate(req2); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated without Tailscale-User-Name, got %v", err)
	}

	req2.Header.Set("Tailscale-User-Name", "Alice")
	p2, err := strict.Authenticate(req2)
	if err != nil {
		t.Fatalf("unexpected error with valid headers: %v", err)
	}
	if p2.TenantID != "acme" || p2.UserID != "eng-alice@example.com" {
		t.Fatalf("unexpected strict principal: %+v", p2)
	}

	req2.Header.Set("Tailscale-User-Login", "sales-bob@example.com")
	if _, err := strict.Authenticate(req2); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated for mismatched prefix, got %v", err)
	}
}

func TestPrincipalContextRoundTrip(t *testing.T) {
	if _, ok := PrincipalFromContext(context.Background()); ok {
		t.Fatal("expected no principal in empty context")
	}
	want := Principal{TenantID: "t1", UserID: "u1"}
	ctx := WithPrincipal(context.Background(), want)
	got, ok := PrincipalFromContext(ctx)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got (%+v, %v), want (%+v, true)", got, ok, want)
	}
}

func TestServerDefaultAndStrictAuthMiddleware(t *testing.T) {
	// Default server uses NoopAuthenticator: local requests succeed without headers.
	defaultSrv := NewServer(Config{}, ServerDependencies{})
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19501/api/v1/fleet", nil)
	req.Host = "127.0.0.1:19501"
	rec := httptest.NewRecorder()
	defaultSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("default /api/v1/fleet status = %d, want 200", rec.Code)
	}

	// Strict TailscaleWhoIsAuth: protected API routes reject unauthenticated requests
	// with 401, while /api/v1/health and static routes remain accessible.
	var observedPrincipal Principal
	var observedOK bool
	strictSrv := NewServer(Config{}, ServerDependencies{
		Authenticator: TailscaleWhoIsAuth{TenantID: "tailnet"},
		ExtraRoutes: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/whoami", func(w http.ResponseWriter, r *http.Request) {
				observedPrincipal, observedOK = PrincipalFromContext(r.Context())
				writeJSON(w, http.StatusOK, observedPrincipal)
			})
		},
		StaticHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Unauthenticated API call -> 401.
	unauthReq := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/api/v1/whoami", nil)
	unauthReq.Host = "node.tailnet.ts.net"
	unauthRec := httptest.NewRecorder()
	strictSrv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/v1/whoami status = %d, want 401", unauthRec.Code)
	}

	// Health endpoint remains accessible without auth headers.
	healthReq := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/api/v1/health", nil)
	healthReq.Host = "node.tailnet.ts.net"
	healthRec := httptest.NewRecorder()
	strictSrv.Handler().ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("unauthenticated /api/v1/health status = %d, want 200", healthRec.Code)
	}

	// Static root remains accessible without auth headers.
	staticReq := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/", nil)
	staticReq.Host = "node.tailnet.ts.net"
	staticRec := httptest.NewRecorder()
	strictSrv.Handler().ServeHTTP(staticRec, staticReq)
	if staticRec.Code != http.StatusOK {
		t.Fatalf("unauthenticated / status = %d, want 200", staticRec.Code)
	}

	// Authenticated API call -> 200 with Principal in context.
	authReq := httptest.NewRequest(http.MethodGet, "http://node.tailnet.ts.net/api/v1/whoami", nil)
	authReq.Host = "node.tailnet.ts.net"
	authReq.Header.Set("Tailscale-User-Login", "alice@example.com")
	authRec := httptest.NewRecorder()
	strictSrv.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authenticated /api/v1/whoami status = %d, want 200", authRec.Code)
	}
	if !observedOK || observedPrincipal.TenantID != "tailnet" || observedPrincipal.UserID != "alice@example.com" {
		t.Fatalf("unexpected context principal (%+v, %v)", observedPrincipal, observedOK)
	}
	var body Principal
	if err := json.NewDecoder(authRec.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !reflect.DeepEqual(body, observedPrincipal) {
		t.Fatalf("body = %+v, want %+v", body, observedPrincipal)
	}
}

func TestPrincipalOrgFieldsAndApprovedByTrailer(t *testing.T) {
	noopP, err := (NoopAuthenticator{}).Authenticate(httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if err != nil {
		t.Fatalf("NoopAuthenticator: %v", err)
	}
	if noopP.OrgID != "local" || noopP.EffectiveOrgID() != "local" || noopP.UserID != "local-operator" {
		t.Fatalf("unexpected NoopAuthenticator principal: %+v", noopP)
	}
	if got := noopP.ApprovedByTrailer(); got != "local-operator (org=local)" {
		t.Fatalf("NoopAuthenticator.ApprovedByTrailer() = %q", got)
	}

	// TailscaleWhoIsAuth populates OrgID and Email when login contains '@'.
	tsReq := httptest.NewRequest(http.MethodGet, "http://node.ts.net/", nil)
	tsReq.Header.Set("Tailscale-User-Login", "dave@example.com")
	tsP, err := (TailscaleWhoIsAuth{TenantID: "acme"}).Authenticate(tsReq)
	if err != nil {
		t.Fatalf("TailscaleWhoIsAuth: %v", err)
	}
	if tsP.OrgID != "acme" || tsP.Email != "dave@example.com" {
		t.Fatalf("unexpected Tailscale principal: %+v", tsP)
	}

	// Sanitise CR/LF injection in ApprovedByTrailer.
	injected := Principal{
		OrgID:  "acme\r\nEvil: 1",
		UserID: "alice\nBSQ-Role: admin",
		Email:  "alice@example.com\r",
	}
	trailer := injected.ApprovedByTrailer()
	if trailer != "aliceBSQ-Role: admin <alice@example.com>" {
		t.Fatalf("unexpected sanitised trailer: %q", trailer)
	}
}
