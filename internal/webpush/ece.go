package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// DefaultRecordSize is the RFC 8291 / RFC 8188 record size (4096 octets).
	DefaultRecordSize = 4096
	// ECEHeaderSize is the aes128gcm header size: salt(16) + rs(4) + idlen(1) + keyid(65).
	ECEHeaderSize = 86
	// MaxPlaintextBytes is the maximum plaintext length that fits inside a
	// single 4096-byte aes128gcm record: 4096 - 86 (header) - 16 (GCM tag) - 1 (0x02 delimiter).
	MaxPlaintextBytes = 3993
)

type eceKeyMaterial struct {
	ecdhSecret []byte
	prkKey     []byte
	ikm        []byte
	prk        []byte
	cek        []byte
	nonce      []byte
}

// Encrypt encrypts plaintext using RFC 8291 + RFC 8188 (aes128gcm) for a
// subscriber's P-256 public key and 16-byte authentication secret (both
// base64url-encoded without padding).
func Encrypt(plaintext []byte, uaPubBase64URL, authSecretBase64URL string) ([]byte, error) {
	if len(plaintext) > MaxPlaintextBytes {
		return nil, fmt.Errorf("webpush: plaintext length %d exceeds MaxPlaintextBytes (%d)", len(plaintext), MaxPlaintextBytes)
	}

	uaPub, err := base64URLDecodeNoPad(uaPubBase64URL)
	if err != nil {
		return nil, fmt.Errorf("webpush: decode ua public key: %w", err)
	}
	authSecret, err := base64URLDecodeNoPad(authSecretBase64URL)
	if err != nil {
		return nil, fmt.Errorf("webpush: decode auth secret: %w", err)
	}

	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpush: generate ephemeral P-256 key: %w", err)
	}

	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("webpush: generate salt: %w", err)
	}

	return encryptDeterministic(plaintext, uaPub, authSecret, asPriv, salt, DefaultRecordSize)
}

func encryptDeterministic(plaintext, uaPub, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte, rs uint32) ([]byte, error) {
	if len(plaintext) > MaxPlaintextBytes {
		return nil, fmt.Errorf("webpush: plaintext length %d exceeds MaxPlaintextBytes (%d)", len(plaintext), MaxPlaintextBytes)
	}

	km, asPub, err := deriveECEKeyMaterial(uaPub, authSecret, asPriv, salt)
	if err != nil {
		return nil, err
	}

	if rs < ECEHeaderSize+17 {
		return nil, fmt.Errorf("webpush: invalid record size %d", rs)
	}

	// Plaintext record with final-record delimiter 0x02 (RFC 8188 §2).
	record := make([]byte, len(plaintext)+1)
	copy(record, plaintext)
	record[len(plaintext)] = 0x02

	block, err := aes.NewCipher(km.cek)
	if err != nil {
		return nil, fmt.Errorf("webpush: create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("webpush: create GCM: %w", err)
	}
	ciphertext := gcm.Seal(nil, km.nonce, record, nil)

	out := make([]byte, ECEHeaderSize+len(ciphertext))
	copy(out[0:16], salt)
	binary.BigEndian.PutUint32(out[16:20], rs)
	out[20] = byte(len(asPub))
	copy(out[21:ECEHeaderSize], asPub)
	copy(out[ECEHeaderSize:], ciphertext)
	return out, nil
}

func deriveECEKeyMaterial(uaPub, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) (*eceKeyMaterial, []byte, error) {
	if asPriv == nil {
		return nil, nil, errors.New("webpush: ephemeral private key is nil")
	}
	if len(uaPub) != 65 || uaPub[0] != 0x04 {
		return nil, nil, fmt.Errorf("webpush: invalid ua public key length %d (expected 65-byte uncompressed X9.62)", len(uaPub))
	}
	uaKey, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: invalid ua P-256 public key: %w", err)
	}
	if len(authSecret) != 16 {
		return nil, nil, fmt.Errorf("webpush: invalid auth secret length %d (expected 16)", len(authSecret))
	}
	if len(salt) != 16 {
		return nil, nil, fmt.Errorf("webpush: invalid salt length %d (expected 16)", len(salt))
	}

	asPub := asPriv.PublicKey().Bytes()
	if len(asPub) != 65 || asPub[0] != 0x04 {
		return nil, nil, fmt.Errorf("webpush: unexpected as public key length %d", len(asPub))
	}

	// Stage 1 (RFC 8291 §3.3): ECDH + auth_secret -> IKM
	ecdhSecret, err := asPriv.ECDH(uaKey)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: ECDH key agreement: %w", err)
	}
	prkKey, err := hkdf.Extract(sha256.New, ecdhSecret, authSecret)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: HKDF-Extract PRK_key: %w", err)
	}

	keyInfo := make([]byte, 0, len("WebPush: info\x00")+65+65)
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPub...)
	keyInfo = append(keyInfo, asPub...)

	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: HKDF-Expand IKM: %w", err)
	}

	// Stage 2 (RFC 8291 §3.4 / RFC 8188): salt + IKM -> CEK + NONCE
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: HKDF-Extract PRK: %w", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: HKDF-Expand CEK: %w", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, nil, fmt.Errorf("webpush: HKDF-Expand NONCE: %w", err)
	}

	return &eceKeyMaterial{
		ecdhSecret: ecdhSecret,
		prkKey:     prkKey,
		ikm:        ikm,
		prk:        prk,
		cek:        cek,
		nonce:      nonce,
	}, asPub, nil
}
