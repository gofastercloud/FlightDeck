package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustB64Decode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64 decode %q: %v", s, err)
	}
	return b
}

func TestRFC8291AppendixAVector(t *testing.T) {
	const (
		plaintext = "When I grow up, I want to be a watermelon"

		asPubB64    = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
		asPrivB64   = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
		uaPubB64    = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
		saltB64     = "DGv6ra1nlYgDCS1FRnbzlw"
		authB64     = "BTBZMqHH6r4Tts7J_aSIgg"
		wantECDH    = "kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs"
		wantPRKKey  = "Snr3JMxaHVDXHWJn5wdC52WjpCtd2EIEGBykDcZW32k"
		wantIKM     = "S4lYMb_L0FxCeq0WhDx813KgSYqU26kOyzWUdsXYyrg"
		wantPRK     = "09_eUZGrsvxChDCGRCdkLiDXrReGOEVeSCdCcPBSJSc"
		wantCEK     = "oIhVW04MRdy2XN9CiKLxTg"
		wantNONCE   = "4h_95klXJ5E_qnoN"
		wantHeader  = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
		wantCipher  = "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ"
	)

	asPrivBytes := mustB64Decode(t, asPrivB64)
	asPriv, err := ecdh.P256().NewPrivateKey(asPrivBytes)
	if err != nil {
		t.Fatalf("NewPrivateKey(as_private): %v", err)
	}
	uaPub := mustB64Decode(t, uaPubB64)
	authSecret := mustB64Decode(t, authB64)
	salt := mustB64Decode(t, saltB64)

	km, asPub, err := deriveECEKeyMaterial(uaPub, authSecret, asPriv, salt)
	if err != nil {
		t.Fatalf("deriveECEKeyMaterial: %v", err)
	}

	if !bytes.Equal(asPub, mustB64Decode(t, asPubB64)) {
		t.Fatalf("as_public mismatch: got %x, want %x", asPub, mustB64Decode(t, asPubB64))
	}
	if !bytes.Equal(km.ecdhSecret, mustB64Decode(t, wantECDH)) {
		t.Fatalf("ecdh_secret mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.ecdhSecret))
	}
	if !bytes.Equal(km.prkKey, mustB64Decode(t, wantPRKKey)) {
		t.Fatalf("PRK_key mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.prkKey))
	}
	if !bytes.Equal(km.ikm, mustB64Decode(t, wantIKM)) {
		t.Fatalf("IKM mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.ikm))
	}
	if !bytes.Equal(km.prk, mustB64Decode(t, wantPRK)) {
		t.Fatalf("PRK mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.prk))
	}
	if !bytes.Equal(km.cek, mustB64Decode(t, wantCEK)) {
		t.Fatalf("CEK mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.cek))
	}
	if !bytes.Equal(km.nonce, mustB64Decode(t, wantNONCE)) {
		t.Fatalf("NONCE mismatch: got %s", base64.RawURLEncoding.EncodeToString(km.nonce))
	}

	got, err := encryptDeterministic([]byte(plaintext), uaPub, authSecret, asPriv, salt, 4096)
	if err != nil {
		t.Fatalf("encryptDeterministic: %v", err)
	}
	wantFull := append(mustB64Decode(t, wantHeader), mustB64Decode(t, wantCipher)...)
	if len(got) != 144 {
		t.Fatalf("expected 144 bytes, got %d", len(got))
	}
	if !bytes.Equal(got, wantFull) {
		t.Fatalf("full encrypted payload mismatch:\ngot:  %s\nwant: %s",
			base64.RawURLEncoding.EncodeToString(got),
			base64.RawURLEncoding.EncodeToString(wantFull))
	}
}

func decryptForTest(t *testing.T, payload []byte, uaPriv *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(payload) < ECEHeaderSize+17 {
		t.Fatalf("ciphertext too short: %d", len(payload))
	}
	salt := payload[0:16]
	rs := binary.BigEndian.Uint32(payload[16:20])
	if rs != DefaultRecordSize {
		t.Fatalf("unexpected rs=%d", rs)
	}
	idLen := int(payload[20])
	if idLen != 65 {
		t.Fatalf("unexpected keyid len=%d", idLen)
	}
	asPubBytes := payload[21:86]
	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		t.Fatalf("parse asPub: %v", err)
	}
	ecdhSecret, err := uaPriv.ECDH(asPub)
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	prkKey, err := hkdf.Extract(sha256.New, ecdhSecret, authSecret)
	if err != nil {
		t.Fatalf("hkdf.Extract PRK_key: %v", err)
	}
	uaPub := uaPriv.PublicKey().Bytes()
	info := append(append([]byte("WebPush: info\x00"), uaPub...), asPubBytes...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	if err != nil {
		t.Fatalf("hkdf.Expand IKM: %v", err)
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		t.Fatalf("hkdf.Extract PRK: %v", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatalf("hkdf.Expand CEK: %v", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatalf("hkdf.Expand NONCE: %v", err)
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("cipher.NewGCM: %v", err)
	}
	plainRecord, err := gcm.Open(nil, nonce, payload[ECEHeaderSize:], nil)
	if err != nil {
		t.Fatalf("gcm.Open: %v", err)
	}
	if len(plainRecord) == 0 || plainRecord[len(plainRecord)-1] != 0x02 {
		t.Fatalf("missing 0x02 delimiter")
	}
	return plainRecord[:len(plainRecord)-1]
}

func TestECERoundTripAndMaxPlaintextBytes(t *testing.T) {
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	authSecret := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, authSecret); err != nil {
		t.Fatalf("rand authSecret: %v", err)
	}

	uaPubB64 := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(authSecret)

	maxPlain := bytes.Repeat([]byte("A"), MaxPlaintextBytes)
	enc, err := Encrypt(maxPlain, uaPubB64, authB64)
	if err != nil {
		t.Fatalf("Encrypt(MaxPlaintextBytes): %v", err)
	}
	if len(enc) != DefaultRecordSize {
		t.Fatalf("expected encrypted MaxPlaintextBytes to be %d bytes, got %d", DefaultRecordSize, len(enc))
	}
	dec := decryptForTest(t, enc, uaPriv, authSecret)
	if !bytes.Equal(dec, maxPlain) {
		t.Fatalf("round-trip decrypted plaintext mismatch")
	}

	tooLong := bytes.Repeat([]byte("A"), MaxPlaintextBytes+1)
	if _, err := Encrypt(tooLong, uaPubB64, authB64); err == nil {
		t.Fatalf("expected error for plaintext length %d > MaxPlaintextBytes", len(tooLong))
	}
}

func TestVAPIDKeysAndJWT(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "webpush-vapid.json")

	k1, err := LoadOrCreateVAPIDKeys(path)
	if err != nil {
		t.Fatalf("LoadOrCreateVAPIDKeys create: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat vapid file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}

	pubBytes := mustB64Decode(t, k1.PublicKey)
	if len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		t.Fatalf("expected 65-byte uncompressed X9.62 public key, got %d bytes", len(pubBytes))
	}

	k2, err := LoadOrCreateVAPIDKeys(path)
	if err != nil {
		t.Fatalf("LoadOrCreateVAPIDKeys reload: %v", err)
	}
	if k1.PublicKey != k2.PublicKey || k1.PrivateKey.D.Cmp(k2.PrivateKey.D) != 0 {
		t.Fatalf("reloaded VAPID keys differ from initial keys")
	}

	now := time.Unix(1700000000, 0).UTC()
	headerVal, err := k1.BuildAuthHeader("https://web.push.apple.com/Q/abc", "mailto:ops@example.com", 48*time.Hour, now)
	if err != nil {
		t.Fatalf("BuildAuthHeader: %v", err)
	}
	if !strings.HasPrefix(headerVal, "vapid t=") || !strings.Contains(headerVal, ", k="+k1.PublicKey) {
		t.Fatalf("unexpected Authorization header format: %q", headerVal)
	}

	jwtPart := strings.TrimPrefix(strings.Split(headerVal, ", k=")[0], "vapid t=")
	parts := strings.Split(jwtPart, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}

	var hdr vapidJWTHeader
	if err := json.Unmarshal(mustB64Decode(t, parts[0]), &hdr); err != nil {
		t.Fatalf("unmarshal JWT header: %v", err)
	}
	if hdr.Typ != "JWT" || hdr.Alg != "ES256" {
		t.Fatalf("unexpected JWT header: %+v", hdr)
	}

	var claims vapidJWTClaims
	if err := json.Unmarshal(mustB64Decode(t, parts[1]), &claims); err != nil {
		t.Fatalf("unmarshal JWT claims: %v", err)
	}
	if claims.Aud != "https://web.push.apple.com" {
		t.Fatalf("unexpected aud: %q", claims.Aud)
	}
	if claims.Sub != "mailto:ops@example.com" {
		t.Fatalf("unexpected sub: %q", claims.Sub)
	}
	// 48h must be capped at 24h per RFC 8292 §2.1.
	if claims.Exp != now.Add(24*time.Hour).Unix() {
		t.Fatalf("expected exp capped at 24h (%d), got %d", now.Add(24*time.Hour).Unix(), claims.Exp)
	}

	sigBytes := mustB64Decode(t, parts[2])
	if len(sigBytes) != 64 {
		t.Fatalf("expected 64-byte raw r||s signature, got %d", len(sigBytes))
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&k1.PrivateKey.PublicKey, digest[:], r, s) {
		t.Fatalf("ECDSA signature verification failed")
	}

	// Default 12h TTL when ttl <= 0.
	defaultHdr, err := k1.BuildAuthHeader("https://fcm.googleapis.com/fcm/send/123", "mailto:ops@example.com", 0, now)
	if err != nil {
		t.Fatalf("BuildAuthHeader default TTL: %v", err)
	}
	defaultJWT := strings.TrimPrefix(strings.Split(defaultHdr, ", k=")[0], "vapid t=")
	defaultParts := strings.Split(defaultJWT, ".")
	var defaultClaims vapidJWTClaims
	if err := json.Unmarshal(mustB64Decode(t, defaultParts[1]), &defaultClaims); err != nil {
		t.Fatalf("unmarshal default claims: %v", err)
	}
	if defaultClaims.Exp != now.Add(12*time.Hour).Unix() {
		t.Fatalf("expected default 12h exp (%d), got %d", now.Add(12*time.Hour).Unix(), defaultClaims.Exp)
	}
}

func TestValidateEndpointSSRF(t *testing.T) {
	valid := []string{
		"https://web.push.apple.com/Q/abc123",
		"https://fcm.googleapis.com/fcm/send/xyz",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://wns2-bl2p.notify.windows.com/w/?token=123",
		"https://fcm.googleapis.com:443/fcm/send/xyz",
		"https://WEB.PUSH.APPLE.COM/Q/upper",
	}
	for _, u := range valid {
		if err := ValidateEndpoint(u); err != nil {
			t.Errorf("ValidateEndpoint(%q) unexpectedly failed: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"http://fcm.googleapis.com/fcm/send/xyz",
		"https://127.0.0.1/push",
		"https://[::1]/push",
		"https://localhost/push",
		"https://evil.com/push",
		"https://push.apple.com.evil.com/push",
		"https://push.apple.com/push",
		"https://.push.apple.com/push",
		"https://user@fcm.googleapis.com/fcm/send/xyz",
		"https://fcm.googleapis.com:8443/fcm/send/xyz",
		"https://fcm.googleapis.com./fcm/send/xyz",
	}
	for _, u := range invalid {
		if err := ValidateEndpoint(u); err == nil {
			t.Errorf("ValidateEndpoint(%q) unexpectedly succeeded", u)
		}
	}
}

func newTestSubscription(t *testing.T, endpoint string) Subscription {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	auth := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, auth); err != nil {
		t.Fatalf("rand auth: %v", err)
	}
	return Subscription{
		Endpoint: endpoint,
		Keys: SubscriptionKeys{
			P256dh: base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
			Auth:   base64.RawURLEncoding.EncodeToString(auth),
		},
		Label: "test-device",
	}
}

func TestStoreFlockAndLifecycle(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "webpush-subs.json")
	store := NewStore(storePath)

	const n = 12
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ep := "https://fcm.googleapis.com/fcm/send/sub-" + string(rune('a'+idx))
			if err := store.Upsert(newTestSubscription(t, ep)); err != nil {
				t.Errorf("Upsert %d: %v", idx, err)
			}
			if _, err := store.List(); err != nil {
				t.Errorf("List %d: %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat store: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}

	subs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(subs) != n {
		t.Fatalf("expected %d subscriptions, got %d", n, len(subs))
	}

	if err := store.Delete(subs[0].Endpoint); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := store.Prune([]string{subs[1].Endpoint, subs[2].Endpoint}); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	after, err := store.List()
	if err != nil {
		t.Fatalf("List after prune: %v", err)
	}
	if len(after) != n-3 {
		t.Fatalf("expected %d subscriptions after delete/prune, got %d", n-3, len(after))
	}
}

func TestDeclarativePayloadAndSenderBroadcast(t *testing.T) {
	verboseBody := strings.Repeat("Approval needed for command execution. ", 200)
	payload, err := BuildDeclarativePayload(
		"Approval Required",
		verboseBody,
		"https://flightdeck.local/approvals/apr-123",
		FlightDeckMeta{
			ApprovalID: "apr-123",
			Session:    "FD-FlightDeck",
			Host:       "macbook",
			Kind:       "exec",
			Severity:   "high",
			DeepLink:   "flightdeck://approvals/apr-123",
		},
	)
	if err != nil {
		t.Fatalf("BuildDeclarativePayload: %v", err)
	}
	if len(payload) > MaxPlaintextBytes {
		t.Fatalf("payload len %d exceeds MaxPlaintextBytes %d", len(payload), MaxPlaintextBytes)
	}
	var decoded DeclarativePayload
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal declarative payload: %v", err)
	}
	if decoded.WebPush != 8030 {
		t.Fatalf("expected web_push=8030, got %d", decoded.WebPush)
	}
	if !strings.HasSuffix(decoded.Notification.Body, "...") {
		t.Fatalf("expected truncated body to end with ...")
	}

	topic1 := TopicForApproval("apr-123")
	topic2 := TopicForApproval("apr-123")
	if len(topic1) != 32 || topic1 != topic2 {
		t.Fatalf("unexpected TopicForApproval: %q", topic1)
	}

	// Spin up TLS test server with 4 routes: 201, 404, 410, 500, and 302 redirect.
	type capturedReq struct {
		headers http.Header
		body    []byte
	}
	var mu sync.Mutex
	captured := make(map[string]capturedReq)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured[r.URL.Path] = capturedReq{headers: r.Header.Clone(), body: body}
		mu.Unlock()

		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusCreated)
		case "/notfound":
			w.WriteHeader(http.StatusNotFound)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/err":
			w.WriteHeader(http.StatusInternalServerError)
		case "/redirect":
			http.Redirect(w, r, "https://127.0.0.1/evil", http.StatusFound)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	vapid, err := LoadOrCreateVAPIDKeys(filepath.Join(tmpDir, "vapid.json"))
	if err != nil {
		t.Fatalf("LoadOrCreateVAPIDKeys: %v", err)
	}
	store := NewStore(filepath.Join(tmpDir, "subs.json"))

	// Write test subscriptions directly (bypassing SSRF check for httptest local URLs).
	subs := []Subscription{
		newTestSubscription(t, srv.URL+"/ok"),
		newTestSubscription(t, srv.URL+"/notfound"),
		newTestSubscription(t, srv.URL+"/gone"),
		newTestSubscription(t, srv.URL+"/err"),
	}
	if err := store.writeUnlocked(subs); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	sender := &Sender{
		VAPID:             vapid,
		Store:             store,
		Client:            srv.Client(),
		Subject:           "mailto:flightdeck@localhost",
		endpointValidator: func(string) error { return nil },
	}

	results, err := sender.Broadcast(context.Background(), payload, SendOptions{
		TTL:     900 * time.Second,
		Urgency: "high",
		Topic:   topic1,
	})
	if err != nil {
		t.Fatalf("Broadcast: %v", err)
	}
	if len(results) != 4 {
		t.Fatalf("expected 4 results, got %d", len(results))
	}

	// Verify headers on /ok.
	mu.Lock()
	okReq := captured["/ok"]
	mu.Unlock()
	if got := okReq.headers.Get("Content-Encoding"); got != "aes128gcm" {
		t.Errorf("Content-Encoding = %q, want aes128gcm", got)
	}
	if got := okReq.headers.Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("Content-Type = %q, want application/octet-stream", got)
	}
	if got := okReq.headers.Get("TTL"); got != "900" {
		t.Errorf("TTL = %q, want 900", got)
	}
	if got := okReq.headers.Get("Urgency"); got != "high" {
		t.Errorf("Urgency = %q, want high", got)
	}
	if got := okReq.headers.Get("Topic"); got != topic1 {
		t.Errorf("Topic = %q, want %q", got, topic1)
	}
	if auth := okReq.headers.Get("Authorization"); !strings.HasPrefix(auth, "vapid t=") {
		t.Errorf("Authorization = %q, want vapid t=...", auth)
	}
	if len(okReq.body) <= ECEHeaderSize {
		t.Errorf("expected encrypted body > %d bytes, got %d", ECEHeaderSize, len(okReq.body))
	}

	// 404 and 410 must be pruned; 201 and 500 must be retained.
	remaining, err := store.List()
	if err != nil {
		t.Fatalf("List after Broadcast: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining subscriptions after pruning 404/410, got %d", len(remaining))
	}
	for _, r := range remaining {
		if r.Endpoint != srv.URL+"/ok" && r.Endpoint != srv.URL+"/err" {
			t.Errorf("unexpected remaining endpoint %q", r.Endpoint)
		}
	}

	// Redirects must be blocked even when endpointValidator allows the initial URL.
	redirSub := newTestSubscription(t, srv.URL+"/redirect")
	if _, err := sender.Send(context.Background(), redirSub, payload, SendOptions{}); err == nil {
		t.Fatalf("expected redirect to be rejected")
	}
}
