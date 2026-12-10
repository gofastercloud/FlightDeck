// Package webpush implements a pure-stdlib Web Push engine (RFC 8292 VAPID,
// RFC 8291 / RFC 8188 aes128gcm payload encryption, SSRF-safe subscription
// storage, and Safari 18.4+ / RFC 8030 declarative push delivery).
package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	defaultVAPIDTTL = 12 * time.Hour
	maxVAPIDTTL     = 24 * time.Hour
)

// VAPIDKeys holds an ES256 (P-256) key pair for RFC 8292 VAPID authentication.
type VAPIDKeys struct {
	PrivateKey *ecdsa.PrivateKey
	// PublicKey is the 65-byte uncompressed X9.62 point (0x04 || X || Y)
	// encoded with base64url without padding.
	PublicKey string
	publicRaw []byte
}

type persistedVAPID struct {
	PrivateKey string `json:"d"`
	PublicKey  string `json:"k"`
}

// DefaultVAPIDPath returns the default path for persisted VAPID keys:
// $XDG_STATE_HOME/flightdeck/webpush-vapid.json, falling back to
// ~/.local/state/flightdeck/webpush-vapid.json.
func DefaultVAPIDPath() string {
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return filepath.Join(os.TempDir(), "flightdeck", "webpush-vapid.json")
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(stateHome, "flightdeck", "webpush-vapid.json")
}

// LoadOrCreateVAPIDKeys loads existing VAPID keys from path or generates and
// atomically persists a new P-256 key pair under an exclusive Flock.
func LoadOrCreateVAPIDKeys(path string) (*VAPIDKeys, error) {
	if path == "" {
		path = DefaultVAPIDPath()
	}

	var keys *VAPIDKeys
	err := withFlock(path+".lock", true, func() error {
		data, err := os.ReadFile(path)
		if err == nil {
			loaded, parseErr := parsePersistedVAPID(data)
			if parseErr != nil {
				return parseErr
			}
			keys = loaded
			return nil
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("webpush: read vapid keys %s: %w", path, err)
		}

		generated, err := generateVAPIDKeys()
		if err != nil {
			return err
		}

		dBytes := make([]byte, 32)
		generated.PrivateKey.D.FillBytes(dBytes)
		payload, err := json.MarshalIndent(persistedVAPID{
			PrivateKey: base64.RawURLEncoding.EncodeToString(dBytes),
			PublicKey:  generated.PublicKey,
		}, "", "  ")
		if err != nil {
			return fmt.Errorf("webpush: marshal vapid keys: %w", err)
		}
		payload = append(payload, '\n')

		if err := writeFileAtomic(path, payload, 0o600); err != nil {
			return fmt.Errorf("webpush: write vapid keys: %w", err)
		}
		keys = generated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func generateVAPIDKeys() (*VAPIDKeys, error) {
	ecdhPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpush: generate P-256 key: %w", err)
	}
	return vapidKeysFromBytes(ecdhPriv.Bytes())
}

func parsePersistedVAPID(data []byte) (*VAPIDKeys, error) {
	var stored persistedVAPID
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("webpush: parse vapid keys: %w", err)
	}
	dBytes, err := base64.RawURLEncoding.DecodeString(stored.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("webpush: decode vapid private key: %w", err)
	}
	keys, err := vapidKeysFromBytes(dBytes)
	if err != nil {
		return nil, err
	}
	if stored.PublicKey != "" && stored.PublicKey != keys.PublicKey {
		return nil, errors.New("webpush: persisted vapid public key mismatch")
	}
	return keys, nil
}

func vapidKeysFromBytes(dBytes []byte) (*VAPIDKeys, error) {
	if len(dBytes) != 32 {
		return nil, fmt.Errorf("webpush: invalid P-256 private key length %d", len(dBytes))
	}
	ecdhPriv, err := ecdh.P256().NewPrivateKey(dBytes)
	if err != nil {
		return nil, fmt.Errorf("webpush: invalid P-256 private key: %w", err)
	}
	pubRaw := ecdhPriv.PublicKey().Bytes()
	if len(pubRaw) != 65 || pubRaw[0] != 0x04 {
		return nil, fmt.Errorf("webpush: unexpected uncompressed public key length %d", len(pubRaw))
	}

	priv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(pubRaw[1:33]),
			Y:     new(big.Int).SetBytes(pubRaw[33:65]),
		},
		D: new(big.Int).SetBytes(dBytes),
	}

	return &VAPIDKeys{
		PrivateKey: priv,
		PublicKey:  base64.RawURLEncoding.EncodeToString(pubRaw),
		publicRaw:  pubRaw,
	}, nil
}

type vapidJWTHeader struct {
	Typ string `json:"typ"`
	Alg string `json:"alg"`
}

type vapidJWTClaims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub"`
}

// BuildAuthHeader constructs an RFC 8292 Authorization header value
// ("vapid t=<jwt>, k=<pub>") signed with ES256 using raw 64-byte (r || s).
func (k *VAPIDKeys) BuildAuthHeader(endpoint, subject string, ttl time.Duration, now time.Time) (string, error) {
	if k == nil || k.PrivateKey == nil || k.PublicKey == "" {
		return "", errors.New("webpush: uninitialised VAPID keys")
	}
	if subject == "" {
		return "", errors.New("webpush: VAPID subject is required")
	}

	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("webpush: invalid endpoint URL %q", endpoint)
	}
	aud := u.Scheme + "://" + u.Host

	if ttl <= 0 {
		ttl = defaultVAPIDTTL
	}
	if ttl > maxVAPIDTTL {
		ttl = maxVAPIDTTL
	}
	if now.IsZero() {
		now = time.Now()
	}

	headerJSON, err := json.Marshal(vapidJWTHeader{Typ: "JWT", Alg: "ES256"})
	if err != nil {
		return "", fmt.Errorf("webpush: marshal JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(vapidJWTClaims{
		Aud: aud,
		Exp: now.Add(ttl).Unix(),
		Sub: subject,
	})
	if err != nil {
		return "", fmt.Errorf("webpush: marshal JWT claims: %w", err)
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(claimsJSON)

	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, k.PrivateKey, digest[:])
	if err != nil {
		return "", fmt.Errorf("webpush: sign VAPID JWT: %w", err)
	}

	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])

	jwt := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	return fmt.Sprintf("vapid t=%s, k=%s", jwt, k.PublicKey), nil
}

func withFlock(lockPath string, exclusive bool, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return fmt.Errorf("webpush: create lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("webpush: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()

	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("webpush: flock %s: %w", lockPath, err)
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

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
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
