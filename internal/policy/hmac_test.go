package policy

import (
	"strings"
	"testing"
)

func TestHMACJSONSignAndVerify(t *testing.T) {
	t.Parallel()
	key := []byte("0123456789abcdef0123456789abcdef")
	payload := struct {
		A string `json:"a"`
		B int    `json:"b"`
	}{A: "ok", B: 42}

	sig, err := SignHMACJSON(key, payload)
	if err != nil {
		t.Fatalf("SignHMACJSON: %v", err)
	}
	if len(sig) != 64 {
		t.Fatalf("sig len = %d, want 64", len(sig))
	}
	if err := VerifyHMACJSON(key, payload, sig); err != nil {
		t.Fatalf("VerifyHMACJSON valid: %v", err)
	}
	if err := VerifyHMACJSON([]byte("wrong-key"), payload, sig); err == nil {
		t.Fatal("expected mismatch for wrong key")
	}
	if err := VerifyHMACJSON(key, payload, "short"); err == nil {
		t.Fatal("expected error for short signature")
	}
	if err := VerifyHMACJSON(key, payload, strings.Repeat("z", 64)); err == nil {
		t.Fatal("expected error for non-hex signature")
	}
	if _, err := SignHMACJSON(nil, payload); err == nil {
		t.Fatal("expected error for empty signing key")
	}
	if err := VerifyHMACJSON(nil, payload, sig); err == nil {
		t.Fatal("expected error for empty verification key")
	}
}
