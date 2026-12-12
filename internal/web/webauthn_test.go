package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type syntheticAuthenticator struct {
	key          *ecdsa.PrivateKey
	spkiDER      []byte
	credentialID string
	rpID         string
	origin       string
	signCount    uint32
}

func newSyntheticAuthenticator(t *testing.T, rpID, origin string) *syntheticAuthenticator {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P256: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	credIDBytes := make([]byte, 16)
	if _, err := rand.Read(credIDBytes); err != nil {
		t.Fatalf("rand credID: %v", err)
	}
	return &syntheticAuthenticator{
		key:          priv,
		spkiDER:      spki,
		credentialID: base64.RawURLEncoding.EncodeToString(credIDBytes),
		rpID:         rpID,
		origin:       origin,
		signCount:    1,
	}
}

func (a *syntheticAuthenticator) buildAuthData(rpID string, flags byte, signCount uint32) []byte {
	rpHash := sha256.Sum256([]byte(rpID))
	buf := make([]byte, 37)
	copy(buf[:32], rpHash[:])
	buf[32] = flags
	binary.BigEndian.PutUint32(buf[33:37], signCount)
	return buf
}

func (a *syntheticAuthenticator) registrationPayload(challenge string, flags byte, alg int) RegisterFinishRequest {
	cdJSON, _ := json.Marshal(map[string]string{
		"type":      "webauthn.create",
		"challenge": challenge,
		"origin":    a.origin,
	})
	authData := a.buildAuthData(a.rpID, flags, a.signCount)
	return RegisterFinishRequest{
		CredentialID:      a.credentialID,
		SPKIDerb64:        base64.RawURLEncoding.EncodeToString(a.spkiDER),
		Algorithm:         alg,
		ClientDataJSONB64: base64.RawURLEncoding.EncodeToString(cdJSON),
		AuthDataB64:       base64.RawURLEncoding.EncodeToString(authData),
		Label:             "Test Touch ID",
	}
}

func (a *syntheticAuthenticator) signAssertion(t *testing.T, challenge, nonce string, flags byte, signCount uint32) *WebAuthnAssertion {
	t.Helper()
	cdJSON, _ := json.Marshal(map[string]string{
		"type":      "webauthn.get",
		"challenge": challenge,
		"origin":    a.origin,
	})
	authData := a.buildAuthData(a.rpID, flags, signCount)
	cdHash := sha256.Sum256(cdJSON)
	signed := append(append([]byte(nil), authData...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatalf("SignASN1: %v", err)
	}
	return &WebAuthnAssertion{
		CredentialID:      a.credentialID,
		ClientDataJSONB64: base64.RawURLEncoding.EncodeToString(cdJSON),
		AuthDataB64:       base64.RawURLEncoding.EncodeToString(authData),
		SignatureB64:      base64.RawURLEncoding.EncodeToString(sig),
		Nonce:             nonce,
	}
}

func doJSONReq(t *testing.T, h http.Handler, method, path, host, origin string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type stubRexSource struct {
	blocked []RexBlockedItem
}

func (s *stubRexSource) ListBlocked(context.Context) ([]RexBlockedItem, error) {
	return s.blocked, nil
}

func (s *stubRexSource) CaptureBlock(context.Context, string, string, string, int) (string, error) {
	return "", nil
}

func (s *stubRexSource) CurrentHeadSHA(context.Context, string, string) (string, error) {
	return "abc1234", nil
}

type stubActionDispatcher struct {
	rexInputs []string
}

func (d *stubActionDispatcher) SendRexInput(_ context.Context, _, _, _, input string) error {
	d.rexInputs = append(d.rexInputs, input)
	return nil
}

func (d *stubActionDispatcher) SendEscalationReply(context.Context, PendingApproval, ResolveRequest) error {
	return nil
}

func newTestApprovalServer(t *testing.T, mode string, nowFn func() time.Time) (*Server, *ApprovalEngine, *stubActionDispatcher, *WebAuthnGate, string) {
	t.Helper()
	credsPath := filepath.Join(t.TempDir(), "webauthn-creds.json")
	secret := []byte("0123456789abcdef0123456789abcdef")
	gate, err := NewWebAuthnGate(WebAuthnConfig{
		Mode:       mode,
		RPID:       "localhost",
		CredsPath:  credsPath,
		HMACSecret: secret,
		Now:        nowFn,
	})
	if err != nil {
		t.Fatalf("NewWebAuthnGate: %v", err)
	}

	rex := &stubRexSource{
		blocked: []RexBlockedItem{
			{
				Host:     "local",
				Session:  "BS-App",
				BlockID:  "b1",
				Kind:     "permission",
				StateSeq: "seq-1",
				Title:    "Run tests?",
				Summary:  "Allow running go test",
				HeadSHA:  "abc1234",
			},
			{
				Host:     "local",
				Session:  "BS-App",
				BlockID:  "b2",
				Kind:     "question",
				StateSeq: "seq-2",
				Title:    "Pick option",
				Summary:  "Which option?",
				HeadSHA:  "abc1234",
			},
		},
	}
	disp := &stubActionDispatcher{}
	sse := NewSSEHub(time.Second, 16)
	t.Cleanup(sse.Close)
	eng := NewApprovalEngine(ApprovalEngineConfig{
		ApprovalGrace: time.Millisecond,
		Now:           nowFn,
	}, rex, nil, disp, nil, sse)
	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("eng.Poll: %v", err)
	}

	srv := NewServer(Config{}, ServerDependencies{
		Approvals: eng,
		SSE:       sse,
		WebAuthn:  gate,
	})
	return srv, eng, disp, gate, credsPath
}

func TestWebAuthnEnrollmentPersistenceAndValidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	srv, _, _, gate, credsPath := newTestApprovalServer(t, BiometricModeApprovals, func() time.Time { return now })
	auth := newSyntheticAuthenticator(t, "localhost", "http://localhost:19501")

	// Status before enrollment.
	stRec := doJSONReq(t, srv.Handler(), http.MethodGet, "/api/v1/webauthn/status", "localhost:19501", "", nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status code=%d body=%s", stRec.Code, stRec.Body.String())
	}
	var st map[string]any
	_ = json.Unmarshal(stRec.Body.Bytes(), &st)
	if st["mode"] != "approvals" || st["enrolled"] != false || st["credential_count"] != float64(0) {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// Begin registration.
	begRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	if begRec.Code != http.StatusOK {
		t.Fatalf("register/begin code=%d body=%s", begRec.Code, begRec.Body.String())
	}
	var opts WebAuthnCreationOptions
	if err := json.Unmarshal(begRec.Body.Bytes(), &opts); err != nil {
		t.Fatalf("unmarshal opts: %v", err)
	}
	if opts.RP.ID != "localhost" || len(opts.PubKeyCredParams) != 1 || opts.PubKeyCredParams[0].Alg != WebAuthnAlgES256 {
		t.Fatalf("unexpected creation opts: %+v", opts)
	}

	// Reject wrong algorithm.
	badAlg := auth.registrationPayload(opts.Challenge, WebAuthnFlagUPUV, -257)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", badAlg); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong alg: got %d, want 401", rec.Code)
	}

	// Begin again and reject UV=0.
	begRec2 := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	var opts2 WebAuthnCreationOptions
	_ = json.Unmarshal(begRec2.Body.Bytes(), &opts2)
	noUV := auth.registrationPayload(opts2.Challenge, WebAuthnFlagUP, WebAuthnAlgES256)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", noUV); rec.Code != http.StatusUnauthorized {
		t.Fatalf("UV=0: got %d, want 401", rec.Code)
	}

	// Reject non-P256 key (RSA).
	begRec3 := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	var opts3 WebAuthnCreationOptions
	_ = json.Unmarshal(begRec3.Body.Bytes(), &opts3)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaSPKI, _ := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	badKeyReq := auth.registrationPayload(opts3.Challenge, WebAuthnFlagUPUV, WebAuthnAlgES256)
	badKeyReq.SPKIDerb64 = base64.RawURLEncoding.EncodeToString(rsaSPKI)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", badKeyReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-P256 key: got %d, want 401", rec.Code)
	}

	// Valid registration.
	begRec4 := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	var opts4 WebAuthnCreationOptions
	_ = json.Unmarshal(begRec4.Body.Bytes(), &opts4)
	validReq := auth.registrationPayload(opts4.Challenge, WebAuthnFlagUPUV, WebAuthnAlgES256)
	finRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", validReq)
	if finRec.Code != http.StatusOK {
		t.Fatalf("valid register/finish: got %d body=%s", finRec.Code, finRec.Body.String())
	}

	// Verify 0600 file permissions and reload across a new gate.
	info, err := os.Stat(credsPath)
	if err != nil {
		t.Fatalf("stat creds: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("creds file mode = %o, want 0600", perm)
	}

	gate2, err := NewWebAuthnGate(WebAuthnConfig{
		Mode:      BiometricModeApprovals,
		RPID:      "localhost",
		CredsPath: credsPath,
	})
	if err != nil {
		t.Fatalf("reload gate: %v", err)
	}
	st2, err := gate2.Status()
	if err != nil || st2["enrolled"] != true || st2["credential_count"] != 1 {
		t.Fatalf("reloaded gate status = %+v, err=%v", st2, err)
	}
	_ = gate
}

func TestWebAuthn0RTTStepUpAndFailureCases(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	srv, _, disp, _, _ := newTestApprovalServer(t, BiometricModeApprovals, func() time.Time { return now })
	auth := newSyntheticAuthenticator(t, "localhost", "http://localhost:19501")

	// Enroll credential.
	begRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	var opts WebAuthnCreationOptions
	_ = json.Unmarshal(begRec.Body.Bytes(), &opts)
	finRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", auth.registrationPayload(opts.Challenge, WebAuthnFlagUPUV, WebAuthnAlgES256))
	if finRec.Code != http.StatusOK {
		t.Fatalf("enroll failed: %d %s", finRec.Code, finRec.Body.String())
	}

	// List approvals: verify pre-attached 0-RTT biometric challenge.
	listRec := doJSONReq(t, srv.Handler(), http.MethodGet, "/api/v1/approvals", "localhost:19501", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list approvals: %d", listRec.Code)
	}
	var listResp struct {
		Approvals []PendingApproval `json:"approvals"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listResp.Approvals) == 0 {
		t.Fatal("expected open approvals")
	}
	target := listResp.Approvals[0]
	if target.Biometric == nil || !target.Biometric.Required || target.Biometric.Challenge == "" || target.Biometric.Nonce == "" {
		t.Fatalf("expected pre-attached biometric challenge, got %+v", target.Biometric)
	}

	// 1. Missing assertion -> 401, ActionDispatcher not called.
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing assertion: got %d, want 401", rec.Code)
	}
	if len(disp.rexInputs) != 0 {
		t.Fatalf("dispatcher executed on missing assertion: %+v", disp.rexInputs)
	}

	// 2. Wrong action binding (challenge issued for "approve", submitted for "deny") -> 401.
	badActAssertion := auth.signAssertion(t, target.Biometric.Challenge, target.Biometric.Nonce, WebAuthnFlagUPUV, 2)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{
		Action:   "deny",
		WebAuthn: badActAssertion,
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong action binding: got %d, want 401", rec.Code)
	}

	// Re-fetch fresh challenge for negative tests (since nonce was consumed above).
	fetchChallenge := func() BiometricChallenge {
		r := doJSONReq(t, srv.Handler(), http.MethodGet, "/api/v1/approvals", "localhost:19501", "", nil)
		var lr struct {
			Approvals []PendingApproval `json:"approvals"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &lr)
		for _, ap := range lr.Approvals {
			if ap.ID == target.ID {
				return *ap.Biometric
			}
		}
		t.Fatal("approval missing")
		return BiometricChallenge{}
	}

	// 3. Wrong challenge -> 401.
	ch := fetchChallenge()
	wrongCh := auth.signAssertion(t, "wrong-challenge", ch.Nonce, WebAuthnFlagUPUV, 2)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: wrongCh}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong challenge: got %d, want 401", rec.Code)
	}

	// 4. Wrong origin in clientDataJSON -> 401.
	ch = fetchChallenge()
	savedOrigin := auth.origin
	auth.origin = "https://evil.example.com"
	wrongOrigin := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 2)
	auth.origin = savedOrigin
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: wrongOrigin}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong origin: got %d, want 401", rec.Code)
	}

	// 5. Wrong rpIdHash -> 401.
	ch = fetchChallenge()
	savedRP := auth.rpID
	auth.rpID = "evil.example.com"
	wrongRP := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 2)
	auth.rpID = savedRP
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: wrongRP}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong rpIdHash: got %d, want 401", rec.Code)
	}

	// 6. UV=0 -> 401.
	ch = fetchChallenge()
	noUV := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUP, 2)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: noUV}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("UV=0: got %d, want 401", rec.Code)
	}

	// 7. Invalid signature -> 401.
	ch = fetchChallenge()
	badSig := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 2)
	badSig.SignatureB64 = base64.RawURLEncoding.EncodeToString([]byte("not-a-valid-der-sig"))
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: badSig}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signature: got %d, want 401", rec.Code)
	}

	// 8. Expired 60s challenge -> 401.
	ch = fetchChallenge()
	now = now.Add(61 * time.Second)
	expired := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 2)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: expired}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired challenge: got %d, want 401", rec.Code)
	}

	// 9. Cloned signCount regression (stored=1, submitted=1) -> 401.
	ch = fetchChallenge()
	cloned := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 1)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: cloned}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cloned signCount: got %d, want 401", rec.Code)
	}
	if len(disp.rexInputs) != 0 {
		t.Fatalf("dispatcher should not have been called yet, got %+v", disp.rexInputs)
	}

	// 10. Valid 0-RTT assertion with incremented signCount=2 -> 200 OK & dispatched!
	ch = fetchChallenge()
	valid := auth.signAssertion(t, ch.Challenge, ch.Nonce, WebAuthnFlagUPUV, 2)
	okRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: valid})
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid resolve: got %d body=%s", okRec.Code, okRec.Body.String())
	}
	if len(disp.rexInputs) != 1 {
		t.Fatalf("expected 1 dispatched input, got %d", len(disp.rexInputs))
	}

	// 11. Replay rejection on a second open approval using the same consumed nonce -> 401.
	target2 := listResp.Approvals[1]
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+target2.ID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: valid}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replay: got %d, want 401", rec.Code)
	}
}

func TestWebAuthnModesAndHeadSHABinding(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

	// Mode matrix.
	gateOff, _ := NewWebAuthnGate(WebAuthnConfig{Mode: BiometricModeOff})
	gateApp, _ := NewWebAuthnGate(WebAuthnConfig{Mode: BiometricModeApprovals})
	gateDes, _ := NewWebAuthnGate(WebAuthnConfig{Mode: BiometricModeDestructive})

	if gateOff.RequiresBiometric("escalation", "approve") {
		t.Error("off mode should never require biometric")
	}
	if !gateApp.RequiresBiometric("question", "text") || !gateApp.RequiresBiometric("permission", "deny") {
		t.Error("approvals mode should require biometric for all actions")
	}
	for _, kind := range []string{"escalation", "auth", "permission"} {
		if !gateDes.RequiresBiometric(kind, "approve") || !gateDes.RequiresBiometric(kind, "choice") {
			t.Errorf("destructive mode should require biometric for %s approve/choice", kind)
		}
		if gateDes.RequiresBiometric(kind, "deny") || gateDes.RequiresBiometric(kind, "text") {
			t.Errorf("destructive mode should NOT require biometric for %s deny/text", kind)
		}
	}
	if gateDes.RequiresBiometric("question", "approve") {
		t.Error("destructive mode should NOT require biometric for question")
	}

	// Test destructive mode over HTTP: deny succeeds without assertion, approve requires assertion,
	// and head_sha binding rejects mismatched head_sha.
	srv, _, disp, gate, _ := newTestApprovalServer(t, BiometricModeDestructive, func() time.Time { return now })
	auth := newSyntheticAuthenticator(t, "localhost", "http://localhost:19501")
	begRec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/begin", "localhost:19501", "http://localhost:19501", map[string]any{})
	var opts WebAuthnCreationOptions
	_ = json.Unmarshal(begRec.Body.Bytes(), &opts)
	_ = doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/webauthn/register/finish", "localhost:19501", "http://localhost:19501", auth.registrationPayload(opts.Challenge, WebAuthnFlagUPUV, WebAuthnAlgES256))

	listRec := doJSONReq(t, srv.Handler(), http.MethodGet, "/api/v1/approvals", "localhost:19501", "", nil)
	var lr struct {
		Approvals []PendingApproval `json:"approvals"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &lr)

	var permID, qID string
	for _, ap := range lr.Approvals {
		if ap.Kind == "permission" {
			permID = ap.ID
		} else if ap.Kind == "question" {
			qID = ap.ID
		}
	}

	// Question approve works without WebAuthn in destructive mode.
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+qID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve"}); rec.Code != http.StatusOK {
		t.Fatalf("destructive question approve: got %d body=%s", rec.Code, rec.Body.String())
	}

	// HeadSHA binding mismatch: issue challenge with different head_sha, verify fails against approval's real head_sha.
	chBadSHA, err := gate.IssueStepUpChallenge(permID, "approve", "wrongsha")
	if err != nil {
		t.Fatal(err)
	}
	badSHAAssertion := auth.signAssertion(t, chBadSHA.Challenge, chBadSHA.Nonce, WebAuthnFlagUPUV, 2)
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+permID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "approve", WebAuthn: badSHAAssertion}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong head_sha binding: got %d, want 401", rec.Code)
	}

	// Permission deny works without WebAuthn in destructive mode.
	if rec := doJSONReq(t, srv.Handler(), http.MethodPost, "/api/v1/approvals/"+permID+"/resolve", "localhost:19501", "http://localhost:19501", ResolveRequest{Action: "deny"}); rec.Code != http.StatusOK {
		t.Fatalf("destructive permission deny: got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(disp.rexInputs) != 2 {
		t.Fatalf("expected 2 dispatched inputs, got %d", len(disp.rexInputs))
	}
}

func TestWebAuthnRegisterBeginResidentKeyPreferred(t *testing.T) {
	gate, err := NewWebAuthnGate(WebAuthnConfig{
		Mode:      BiometricModeApprovals,
		RPID:      "localhost",
		CredsPath: filepath.Join(t.TempDir(), "webauthn.json"),
	})
	if err != nil {
		t.Fatalf("NewWebAuthnGate: %v", err)
	}
	opts, err := gate.BeginRegistration()
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	if opts.AuthenticatorSelection.ResidentKey != "preferred" {
		t.Fatalf("ResidentKey = %q, want %q", opts.AuthenticatorSelection.ResidentKey, "preferred")
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"residentKey":"preferred"`) {
		t.Fatalf("serialized registration options missing residentKey:preferred: %s", string(raw))
	}
}
