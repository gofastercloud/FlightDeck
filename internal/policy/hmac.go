package policy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// SignHMACJSON marshals payload to canonical JSON and returns its hex-encoded HMAC-SHA256 signature.
func SignHMACJSON(key []byte, payload any) (string, error) {
	if len(key) == 0 {
		return "", errors.New("hmac signing key is empty")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical HMAC payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// VerifyHMACJSON marshals payload to canonical JSON and verifies sigHex in constant time.
func VerifyHMACJSON(key []byte, payload any, sigHex string) error {
	if len(key) == 0 {
		return errors.New("hmac verification key is empty")
	}
	if len(sigHex) != 64 {
		return errors.New("invalid HMAC signature length")
	}
	gotSig, err := hex.DecodeString(sigHex)
	if err != nil {
		return fmt.Errorf("invalid HMAC signature hex: %w", err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal canonical HMAC payload: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	if !hmac.Equal(gotSig, mac.Sum(nil)) {
		return errors.New("HMAC signature mismatch")
	}
	return nil
}
