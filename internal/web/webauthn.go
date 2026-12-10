package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// WebAuthn protocol and security constants.
const (
	DefaultStepUpChallengeTTL   = 60 * time.Second
	DefaultRegisterChallengeTTL = 2 * time.Minute
	DefaultMaxPendingChallenges = 1024

	WebAuthnFlagUP   byte = 0x01
	WebAuthnFlagUV   byte = 0x04
	WebAuthnFlagUPUV byte = WebAuthnFlagUP | WebAuthnFlagUV

	MinAuthDataBytes      = 37
	WebAuthnAlgES256      = -7
	WebAuthnTimeoutMS     = 60000
	WebAuthnCredsFileMode = os.FileMode(0o600)

	BiometricModeOff         = "off"
	BiometricModeApprovals   = "approvals"
	BiometricModeDestructive = "destructive"
)

var (
	// ErrWebAuthnRequired indicates a missing WebAuthn assertion when required.
	ErrWebAuthnRequired = errors.New("webauthn assertion required")
	// ErrWebAuthnInvalid indicates a malformed, expired, replayed, or unverified WebAuthn payload.
	ErrWebAuthnInvalid = errors.New("webauthn verification failed")
)

// WebAuthnCredential represents a persisted ES256 platform passkey credential.
type WebAuthnCredential struct {
	CredentialID string    `json:"credential_id"`
	SPKIDerb64   string    `json:"spki_der_b64"`
	Label        string    `json:"label,omitempty"`
	SignCount    uint32    `json:"sign_count"`
	CreatedAt    time.Time `json:"created_at"`
}

// WebAuthnConfig configures the zero-CBOR WebAuthnGate.
type WebAuthnConfig struct {
	Mode           string
	RPID           string
	RPName         string
	CredsPath      string
	HMACSecret     []byte
	AllowedOrigins []string
	Now            func() time.Time
	StepUpTTL      time.Duration
	RegisterTTL    time.Duration
	MaxPending     int
}

// BiometricChallenge describes a pre-attached or on-demand 0-RTT WebAuthn challenge.
type BiometricChallenge struct {
	Required      bool     `json:"required"`
	Challenge     string   `json:"challenge,omitempty"`
	Nonce         string   `json:"nonce,omitempty"`
	RPID          string   `json:"rp_id,omitempty"`
	CredentialIDs []string `json:"credential_ids,omitempty"`
}

// WebAuthnAssertion carries the browser's WebAuthn assertion for step-up verification.
type WebAuthnAssertion struct {
	CredentialID      string `json:"credential_id"`
	ClientDataJSONB64 string `json:"client_data_json_b64"`
	AuthDataB64       string `json:"auth_data_b64"`
	SignatureB64      string `json:"signature_b64"`
	Nonce             string `json:"nonce"`
}

// WebAuthnRP identifies the Relying Party in PublicKeyCredentialCreationOptions.
type WebAuthnRP struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// WebAuthnUser identifies the local operator in PublicKeyCredentialCreationOptions.
type WebAuthnUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// WebAuthnCredParam specifies an accepted COSE algorithm.
type WebAuthnCredParam struct {
	Type string `json:"type"`
	Alg  int    `json:"alg"`
}

// WebAuthnAuthSelection constrains enrollment to platform authenticators with UV.
type WebAuthnAuthSelection struct {
	AuthenticatorAttachment string `json:"authenticatorAttachment"`
	UserVerification        string `json:"userVerification"`
}

// WebAuthnCreationOptions mirrors the JSON passed to navigator.credentials.create.
type WebAuthnCreationOptions struct {
	Challenge              string                `json:"challenge"`
	RP                     WebAuthnRP            `json:"rp"`
	User                   WebAuthnUser          `json:"user"`
	PubKeyCredParams       []WebAuthnCredParam   `json:"pubKeyCredParams"`
	AuthenticatorSelection WebAuthnAuthSelection `json:"authenticatorSelection"`
	Timeout                int                   `json:"timeout"`
}

// RegisterFinishRequest carries the zero-CBOR SPKI enrollment payload from the browser.
type RegisterFinishRequest struct {
	CredentialID      string `json:"credential_id"`
	SPKIDerb64        string `json:"spki_der_b64"`
	Algorithm         int    `json:"algorithm"`
	ClientDataJSONB64 string `json:"client_data_json_b64"`
	AuthDataB64       string `json:"auth_data_b64"`
	Label             string `json:"label,omitempty"`
}

type stepUpChallengeEntry struct {
	ExpiresAt  time.Time
	ApprovalID string
	Action     string
	HeadSHA    string
}

type clientDataPayload struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

// WebAuthnGate implements zero-CBOR ES256 WebAuthn registration and 0-RTT step-up verification.
type WebAuthnGate struct {
	cfg           WebAuthnConfig
	hmacSecret    []byte
	allowedOrigin map[string]struct{}

	mu            sync.Mutex
	regChallenges map[string]time.Time
	stepUpNonces  map[string]stepUpChallengeEntry
}

// DefaultWebAuthnCredsPath returns $XDG_STATE_HOME/flightdeck/webauthn-creds.json,
// falling back to ~/.local/state/flightdeck/webauthn-creds.json.
func DefaultWebAuthnCredsPath() string {
	stateHome := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return filepath.Join(os.TempDir(), "flightdeck", "webauthn-creds.json")
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(stateHome, "flightdeck", "webauthn-creds.json")
}

// NewWebAuthnGate constructs a WebAuthnGate with validated defaults.
func NewWebAuthnGate(cfg WebAuthnConfig) (*WebAuthnGate, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = BiometricModeOff
	}
	switch mode {
	case BiometricModeOff, BiometricModeApprovals, BiometricModeDestructive:
	default:
		return nil, fmt.Errorf("invalid biometric mode %q: must be off, approvals, or destructive", cfg.Mode)
	}
	cfg.Mode = mode

	cfg.RPID = strings.TrimSpace(cfg.RPID)
	if cfg.RPID == "" {
		cfg.RPID = "localhost"
	}
	cfg.RPName = strings.TrimSpace(cfg.RPName)
	if cfg.RPName == "" {
		cfg.RPName = "FlightDeck"
	}
	if strings.TrimSpace(cfg.CredsPath) == "" {
		cfg.CredsPath = DefaultWebAuthnCredsPath()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.StepUpTTL <= 0 {
		cfg.StepUpTTL = DefaultStepUpChallengeTTL
	}
	if cfg.RegisterTTL <= 0 {
		cfg.RegisterTTL = DefaultRegisterChallengeTTL
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = DefaultMaxPendingChallenges
	}

	secret := make([]byte, len(cfg.HMACSecret))
	copy(secret, cfg.HMACSecret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, fmt.Errorf("webauthn: generate hmac secret: %w", err)
		}
	}

	allowed := make(map[string]struct{}, len(cfg.AllowedOrigins))
	for _, origin := range cfg.AllowedOrigins {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}

	return &WebAuthnGate{
		cfg:           cfg,
		hmacSecret:    secret,
		allowedOrigin: allowed,
		regChallenges: make(map[string]time.Time),
		stepUpNonces:  make(map[string]stepUpChallengeEntry),
	}, nil
}

// Mode returns the active biometric mode ("off", "approvals", or "destructive").
func (g *WebAuthnGate) Mode() string {
	return g.cfg.Mode
}

// RPID returns the configured WebAuthn Relying Party ID.
func (g *WebAuthnGate) RPID() string {
	return g.cfg.RPID
}

// RequiresBiometric reports whether resolving an approval of kind with action
// requires a WebAuthn assertion under the active mode.
func (g *WebAuthnGate) RequiresBiometric(kind, action string) bool {
	act := normaliseWebAuthnAction(action)
	switch g.cfg.Mode {
	case BiometricModeOff:
		return false
	case BiometricModeApprovals:
		return true
	case BiometricModeDestructive:
		if act != "approve" && act != "choice" {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "escalation", "auth", "permission":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

// Status returns the current biometric mode, enrollment state, and RP ID.
func (g *WebAuthnGate) Status() (map[string]any, error) {
	creds, err := g.loadCredentials()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"mode":             g.cfg.Mode,
		"enrolled":         len(creds) > 0,
		"credential_count": len(creds),
		"rp_id":            g.cfg.RPID,
	}, nil
}

// BeginRegistration issues a single-use 32-byte registration challenge and
// returns PublicKeyCredentialCreationOptions JSON.
func (g *WebAuthnGate) BeginRegistration() (WebAuthnCreationOptions, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return WebAuthnCreationOptions{}, fmt.Errorf("webauthn: generate challenge: %w", err)
	}
	challenge := base64.RawURLEncoding.EncodeToString(raw)
	now := g.cfg.Now()

	g.mu.Lock()
	g.pruneRegChallengesLocked(now)
	if len(g.regChallenges) >= g.cfg.MaxPending {
		evictOldestRegChallenge(g.regChallenges)
	}
	g.regChallenges[challenge] = now.Add(g.cfg.RegisterTTL)
	g.mu.Unlock()

	userID := sha256.Sum256([]byte(g.cfg.RPID))
	return WebAuthnCreationOptions{
		Challenge: challenge,
		RP: WebAuthnRP{
			ID:   g.cfg.RPID,
			Name: g.cfg.RPName,
		},
		User: WebAuthnUser{
			ID:          base64.RawURLEncoding.EncodeToString(userID[:]),
			Name:        "operator",
			DisplayName: "FlightDeck Operator",
		},
		PubKeyCredParams: []WebAuthnCredParam{
			{Type: "public-key", Alg: WebAuthnAlgES256},
		},
		AuthenticatorSelection: WebAuthnAuthSelection{
			AuthenticatorAttachment: "platform",
			UserVerification:        "required",
		},
		Timeout: WebAuthnTimeoutMS,
	}, nil
}

// FinishRegistration verifies a zero-CBOR SPKI enrollment payload and persists
// the credential under Flock.
func (g *WebAuthnGate) FinishRegistration(req RegisterFinishRequest) (WebAuthnCredential, error) {
	if req.Algorithm != WebAuthnAlgES256 {
		return WebAuthnCredential{}, fmt.Errorf("%w: unsupported algorithm %d (expected %d)", ErrWebAuthnInvalid, req.Algorithm, WebAuthnAlgES256)
	}
	if strings.TrimSpace(req.CredentialID) == "" {
		return WebAuthnCredential{}, fmt.Errorf("%w: missing credential_id", ErrWebAuthnInvalid)
	}

	rawClientData, err := decodeBase64Flex(req.ClientDataJSONB64)
	if err != nil {
		return WebAuthnCredential{}, fmt.Errorf("%w: invalid client_data_json_b64", ErrWebAuthnInvalid)
	}
	var cd clientDataPayload
	if err := json.Unmarshal(rawClientData, &cd); err != nil {
		return WebAuthnCredential{}, fmt.Errorf("%w: malformed clientDataJSON", ErrWebAuthnInvalid)
	}
	if cd.Type != "webauthn.create" {
		return WebAuthnCredential{}, fmt.Errorf("%w: unexpected clientDataJSON type %q", ErrWebAuthnInvalid, cd.Type)
	}
	if !g.isOriginAllowed(cd.Origin) {
		return WebAuthnCredential{}, fmt.Errorf("%w: origin %q not allowed", ErrWebAuthnInvalid, cd.Origin)
	}
	if !g.consumeRegChallenge(cd.Challenge) {
		return WebAuthnCredential{}, fmt.Errorf("%w: invalid or expired registration challenge", ErrWebAuthnInvalid)
	}

	authData, err := decodeBase64Flex(req.AuthDataB64)
	if err != nil {
		return WebAuthnCredential{}, fmt.Errorf("%w: invalid auth_data_b64", ErrWebAuthnInvalid)
	}
	if err := g.verifyAuthDataHeader(authData); err != nil {
		return WebAuthnCredential{}, err
	}

	spkiDER, err := decodeBase64Flex(req.SPKIDerb64)
	if err != nil {
		return WebAuthnCredential{}, fmt.Errorf("%w: invalid spki_der_b64", ErrWebAuthnInvalid)
	}
	if _, err := parseP256SPKI(spkiDER); err != nil {
		return WebAuthnCredential{}, err
	}

	cred := WebAuthnCredential{
		CredentialID: strings.TrimSpace(req.CredentialID),
		SPKIDerb64:   base64.RawURLEncoding.EncodeToString(spkiDER),
		Label:        strings.TrimSpace(req.Label),
		SignCount:    binary.BigEndian.Uint32(authData[33:37]),
		CreatedAt:    g.cfg.Now().UTC(),
	}

	if err := g.saveCredential(cred); err != nil {
		return WebAuthnCredential{}, err
	}
	return cred, nil
}

// IssueStepUpChallenge generates a single-use HMAC-bound 0-RTT challenge for
// (approvalID, action, headSHA).
func (g *WebAuthnGate) IssueStepUpChallenge(approvalID, action, headSHA string) (BiometricChallenge, error) {
	nonceRaw := make([]byte, 16)
	if _, err := rand.Read(nonceRaw); err != nil {
		return BiometricChallenge{}, fmt.Errorf("webauthn: generate nonce: %w", err)
	}
	nonceB64 := base64.RawURLEncoding.EncodeToString(nonceRaw)
	normAct := normaliseWebAuthnAction(action)
	challengeBytes := g.computeStepUpChallenge(nonceRaw, approvalID, normAct, headSHA)
	now := g.cfg.Now()

	g.mu.Lock()
	g.pruneStepUpNoncesLocked(now)
	if len(g.stepUpNonces) >= g.cfg.MaxPending {
		evictOldestStepUpNonce(g.stepUpNonces)
	}
	g.stepUpNonces[nonceB64] = stepUpChallengeEntry{
		ExpiresAt:  now.Add(g.cfg.StepUpTTL),
		ApprovalID: approvalID,
		Action:     normAct,
		HeadSHA:    headSHA,
	}
	g.mu.Unlock()

	creds, err := g.loadCredentials()
	if err != nil {
		return BiometricChallenge{}, err
	}
	credIDs := make([]string, 0, len(creds))
	for _, c := range creds {
		credIDs = append(credIDs, c.CredentialID)
	}

	return BiometricChallenge{
		Required:      true,
		Challenge:     base64.RawURLEncoding.EncodeToString(challengeBytes),
		Nonce:         nonceB64,
		RPID:          g.cfg.RPID,
		CredentialIDs: credIDs,
	}, nil
}

// VerifyAssertion validates a step-up WebAuthn assertion against the single-use
// HMAC challenge bound to (approvalID, action, headSHA), checks RP ID hash,
// UP+UV flags, monotonic signCount, and ES256 ASN.1 signature.
func (g *WebAuthnGate) VerifyAssertion(approvalID, action, headSHA string, assertion *WebAuthnAssertion) error {
	if assertion == nil {
		return ErrWebAuthnRequired
	}
	if strings.TrimSpace(assertion.CredentialID) == "" ||
		strings.TrimSpace(assertion.Nonce) == "" ||
		strings.TrimSpace(assertion.ClientDataJSONB64) == "" ||
		strings.TrimSpace(assertion.AuthDataB64) == "" ||
		strings.TrimSpace(assertion.SignatureB64) == "" {
		return fmt.Errorf("%w: incomplete assertion fields", ErrWebAuthnInvalid)
	}

	// Atomically consume the single-use nonce before cryptographic checks to prevent replays.
	if !g.consumeStepUpNonce(assertion.Nonce) {
		return fmt.Errorf("%w: invalid, expired, or replayed nonce", ErrWebAuthnInvalid)
	}

	nonceRaw, err := decodeBase64Flex(assertion.Nonce)
	if err != nil {
		return fmt.Errorf("%w: invalid nonce encoding", ErrWebAuthnInvalid)
	}
	rawClientData, err := decodeBase64Flex(assertion.ClientDataJSONB64)
	if err != nil {
		return fmt.Errorf("%w: invalid client_data_json_b64", ErrWebAuthnInvalid)
	}
	var cd clientDataPayload
	if err := json.Unmarshal(rawClientData, &cd); err != nil {
		return fmt.Errorf("%w: malformed clientDataJSON", ErrWebAuthnInvalid)
	}
	if cd.Type != "webauthn.get" {
		return fmt.Errorf("%w: unexpected clientDataJSON type %q", ErrWebAuthnInvalid, cd.Type)
	}
	if !g.isOriginAllowed(cd.Origin) {
		return fmt.Errorf("%w: origin %q not allowed", ErrWebAuthnInvalid, cd.Origin)
	}

	gotChallenge, err := decodeBase64Flex(cd.Challenge)
	if err != nil {
		return fmt.Errorf("%w: invalid clientDataJSON challenge", ErrWebAuthnInvalid)
	}
	expectedChallenge := g.computeStepUpChallenge(nonceRaw, approvalID, normaliseWebAuthnAction(action), headSHA)
	if !hmac.Equal(gotChallenge, expectedChallenge) {
		return fmt.Errorf("%w: challenge mismatch for approval/action/head_sha", ErrWebAuthnInvalid)
	}

	authData, err := decodeBase64Flex(assertion.AuthDataB64)
	if err != nil {
		return fmt.Errorf("%w: invalid auth_data_b64", ErrWebAuthnInvalid)
	}
	if err := g.verifyAuthDataHeader(authData); err != nil {
		return err
	}

	signature, err := decodeBase64Flex(assertion.SignatureB64)
	if err != nil {
		return fmt.Errorf("%w: invalid signature_b64", ErrWebAuthnInvalid)
	}

	newSignCount := binary.BigEndian.Uint32(authData[33:37])

	var verifyErr error
	err = withWebAuthnFlock(g.cfg.CredsPath+".lock", true, func() error {
		creds, err := readWebAuthnCredsLocked(g.cfg.CredsPath)
		if err != nil {
			return err
		}
		idx := -1
		for i := range creds {
			if creds[i].CredentialID == assertion.CredentialID {
				idx = i
				break
			}
		}
		if idx < 0 {
			verifyErr = fmt.Errorf("%w: unknown credential_id", ErrWebAuthnInvalid)
			return nil
		}

		spkiDER, err := decodeBase64Flex(creds[idx].SPKIDerb64)
		if err != nil {
			verifyErr = fmt.Errorf("%w: corrupted stored spki", ErrWebAuthnInvalid)
			return nil
		}
		pubKey, err := parseP256SPKI(spkiDER)
		if err != nil {
			verifyErr = err
			return nil
		}

		clientDataHash := sha256.Sum256(rawClientData)
		signedData := make([]byte, 0, len(authData)+len(clientDataHash))
		signedData = append(signedData, authData...)
		signedData = append(signedData, clientDataHash[:]...)
		digest := sha256.Sum256(signedData)

		if !ecdsa.VerifyASN1(pubKey, digest[:], signature) {
			verifyErr = fmt.Errorf("%w: signature verification failed", ErrWebAuthnInvalid)
			return nil
		}

		if newSignCount != 0 {
			if newSignCount <= creds[idx].SignCount {
				verifyErr = fmt.Errorf("%w: sign_count regression (%d <= %d)", ErrWebAuthnInvalid, newSignCount, creds[idx].SignCount)
				return nil
			}
			creds[idx].SignCount = newSignCount
			return writeWebAuthnCredsLocked(g.cfg.CredsPath, creds)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return verifyErr
}

func (g *WebAuthnGate) computeStepUpChallenge(nonce []byte, approvalID, action, headSHA string) []byte {
	mac := hmac.New(sha256.New, g.hmacSecret)
	mac.Write(nonce)
	mac.Write([]byte{0})
	mac.Write([]byte(approvalID))
	mac.Write([]byte{0})
	mac.Write([]byte(action))
	mac.Write([]byte{0})
	mac.Write([]byte(headSHA))
	return mac.Sum(nil)
}

func (g *WebAuthnGate) verifyAuthDataHeader(authData []byte) error {
	if len(authData) < MinAuthDataBytes {
		return fmt.Errorf("%w: authData too short (%d < %d)", ErrWebAuthnInvalid, len(authData), MinAuthDataBytes)
	}
	expectedRPHash := sha256.Sum256([]byte(g.cfg.RPID))
	if !hmac.Equal(authData[:32], expectedRPHash[:]) {
		return fmt.Errorf("%w: rpIdHash mismatch", ErrWebAuthnInvalid)
	}
	flags := authData[32]
	if flags&WebAuthnFlagUPUV != WebAuthnFlagUPUV {
		return fmt.Errorf("%w: missing UP/UV flags (got 0x%02x)", ErrWebAuthnInvalid, flags)
	}
	return nil
}

func (g *WebAuthnGate) isOriginAllowed(origin string) bool {
	trimmed := strings.TrimSpace(origin)
	if trimmed == "" {
		return false
	}
	if len(g.allowedOrigin) > 0 {
		_, ok := g.allowedOrigin[trimmed]
		return ok
	}
	return isAllowedOrigin(trimmed)
}

func (g *WebAuthnGate) consumeRegChallenge(challenge string) bool {
	now := g.cfg.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	exp, ok := g.regChallenges[challenge]
	if !ok {
		return false
	}
	delete(g.regChallenges, challenge)
	return !now.After(exp)
}

func (g *WebAuthnGate) consumeStepUpNonce(nonce string) bool {
	now := g.cfg.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.stepUpNonces[nonce]
	if !ok {
		return false
	}
	delete(g.stepUpNonces, nonce)
	return !now.After(entry.ExpiresAt)
}

func (g *WebAuthnGate) pruneRegChallengesLocked(now time.Time) {
	for k, exp := range g.regChallenges {
		if now.After(exp) {
			delete(g.regChallenges, k)
		}
	}
}

func (g *WebAuthnGate) pruneStepUpNoncesLocked(now time.Time) {
	for k, entry := range g.stepUpNonces {
		if now.After(entry.ExpiresAt) {
			delete(g.stepUpNonces, k)
		}
	}
}

func evictOldestRegChallenge(m map[string]time.Time) {
	var oldestKey string
	var oldest time.Time
	for k, exp := range m {
		if oldestKey == "" || exp.Before(oldest) {
			oldestKey = k
			oldest = exp
		}
	}
	if oldestKey != "" {
		delete(m, oldestKey)
	}
}

func evictOldestStepUpNonce(m map[string]stepUpChallengeEntry) {
	var oldestKey string
	var oldest time.Time
	for k, entry := range m {
		if oldestKey == "" || entry.ExpiresAt.Before(oldest) {
			oldestKey = k
			oldest = entry.ExpiresAt
		}
	}
	if oldestKey != "" {
		delete(m, oldestKey)
	}
}

func (g *WebAuthnGate) loadCredentials() ([]WebAuthnCredential, error) {
	var creds []WebAuthnCredential
	err := withWebAuthnFlock(g.cfg.CredsPath+".lock", false, func() error {
		var loadErr error
		creds, loadErr = readWebAuthnCredsLocked(g.cfg.CredsPath)
		return loadErr
	})
	if err != nil {
		return nil, err
	}
	return creds, nil
}

func (g *WebAuthnGate) saveCredential(cred WebAuthnCredential) error {
	return withWebAuthnFlock(g.cfg.CredsPath+".lock", true, func() error {
		creds, err := readWebAuthnCredsLocked(g.cfg.CredsPath)
		if err != nil {
			return err
		}
		replaced := false
		for i := range creds {
			if creds[i].CredentialID == cred.CredentialID {
				creds[i] = cred
				replaced = true
				break
			}
		}
		if !replaced {
			creds = append(creds, cred)
		}
		return writeWebAuthnCredsLocked(g.cfg.CredsPath, creds)
	})
}

func readWebAuthnCredsLocked(path string) ([]WebAuthnCredential, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("webauthn: read credentials %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var creds []WebAuthnCredential
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("webauthn: parse credentials %s: %w", path, err)
	}
	return creds, nil
}

func writeWebAuthnCredsLocked(path string, creds []WebAuthnCredential) error {
	payload, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("webauthn: marshal credentials: %w", err)
	}
	payload = append(payload, '\n')
	if err := writeFileAtomic(path, payload, WebAuthnCredsFileMode); err != nil {
		return fmt.Errorf("webauthn: write credentials: %w", err)
	}
	return nil
}

func withWebAuthnFlock(lockPath string, exclusive bool, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return fmt.Errorf("webauthn: create lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, WebAuthnCredsFileMode)
	if err != nil {
		return fmt.Errorf("webauthn: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()

	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("webauthn: flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	return fn()
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}

func parseP256SPKI(spkiDER []byte) (*ecdsa.PublicKey, error) {
	pubAny, err := x509.ParsePKIXPublicKey(spkiDER)
	if err != nil {
		return nil, fmt.Errorf("%w: parse SPKI public key: %v", ErrWebAuthnInvalid, err)
	}
	ecPub, ok := pubAny.(*ecdsa.PublicKey)
	if !ok || ecPub.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%w: public key must be ECDSA P-256", ErrWebAuthnInvalid)
	}
	return ecPub, nil
}

func decodeBase64Flex(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty base64")
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64")
}

func normaliseWebAuthnAction(action string) string {
	act := strings.ToLower(strings.TrimSpace(action))
	switch act {
	case "yes", "y":
		return "approve"
	case "no", "n":
		return "deny"
	default:
		return act
	}
}

// HTTP handlers for WebAuthn endpoints.

func (s *Server) handleWebAuthnStatus(w http.ResponseWriter, _ *http.Request) {
	if s.webauthn == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":             BiometricModeOff,
			"enrolled":         false,
			"credential_count": 0,
			"rp_id":            "localhost",
		})
		return
	}
	status, err := s.webauthn.Status()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleWebAuthnRegisterBegin(w http.ResponseWriter, _ *http.Request) {
	if s.webauthn == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "webauthn is not configured")
		return
	}
	opts, err := s.webauthn.BeginRegistration()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, opts)
}

func (s *Server) handleWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if s.webauthn == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "webauthn is not configured")
		return
	}
	var req RegisterFinishRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid json body")
		return
	}
	cred, err := s.webauthn.FinishRegistration(req)
	if err != nil {
		if errors.Is(err, ErrWebAuthnInvalid) {
			writeErrorJSON(w, http.StatusUnauthorized, err.Error())
			return
		}
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cred)
}

type webAuthnChallengeRequest struct {
	ApprovalID string `json:"approval_id"`
	Action     string `json:"action"`
	HeadSHA    string `json:"head_sha"`
}

func (s *Server) handleWebAuthnChallenge(w http.ResponseWriter, r *http.Request) {
	var req webAuthnChallengeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if strings.TrimSpace(req.ApprovalID) == "" || strings.TrimSpace(req.Action) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "approval_id and action are required")
		return
	}
	if s.webauthn == nil {
		writeJSON(w, http.StatusOK, BiometricChallenge{Required: false})
		return
	}
	ap, ok := s.approvals.Get(req.ApprovalID)
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, ErrNotFound.Error())
		return
	}
	if !s.webauthn.RequiresBiometric(ap.Kind, req.Action) {
		writeJSON(w, http.StatusOK, BiometricChallenge{Required: false})
		return
	}
	headSHA := req.HeadSHA
	if headSHA == "" {
		headSHA = ap.HeadSHA
	}
	ch, err := s.webauthn.IssueStepUpChallenge(ap.ID, req.Action, headSHA)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ch)
}
