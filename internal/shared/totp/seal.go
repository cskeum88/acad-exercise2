package totp

// 인증 앱 키의 저장 (9-1단계): 데이터베이스나 백업을 본 사람이 키를 읽지 못하게 암호화해서 둔다.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// SealKeyBytes is the length of the key that encrypts stored keys (AES-256).
const SealKeyBytes = 32

// A stored value is either the plain Base32 key or
//
//	v1:<key id>:<base64 of nonce, ciphertext and tag>
//
// A Base32 key never holds a colon, so the two cannot be mistaken. The
// version names the method and the key id the key, without telling it, so a
// later version or a new key can be told from this one.
const sealV1 = "v1"

// Why a stored value cannot be opened. None of them holds the value.
var (
	ErrSealKey   = fmt.Errorf("must be base64 of exactly %d bytes", SealKeyBytes)
	ErrNoSealKey = errors.New("it is encrypted and the server has no key")
	ErrNotSealed = errors.New("it is not encrypted")
	ErrOtherKey  = errors.New("it was encrypted with another key or method")
	ErrTampered  = errors.New("it is damaged or belongs to another administrator")
)

// Sealer encrypts the keys of authenticator apps for storage with
// AES-256-GCM. The administrator ID is bound to the value, so a value copied
// to another administrator does not open. A nil Sealer stores plain values:
// development without a key only, the production configuration refuses it.
type Sealer struct {
	aead   cipher.AEAD
	header string // "v1:<key id>:"
}

// NewSealer reads the key, base64 of 32 random bytes. The error never repeats it.
func NewSealer(key string) (*Sealer, error) {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != SealKeyBytes {
		return nil, ErrSealKey
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, ErrSealKey
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("totp: gcm: %w", err)
	}
	mac := hmac.New(sha256.New, raw)
	mac.Write([]byte("campusmobility authenticator key id"))
	return &Sealer{aead: aead, header: sealV1 + ":" + hex.EncodeToString(mac.Sum(nil)[:4]) + ":"}, nil
}

// Sealed tells whether a stored value is encrypted, by this or any other key.
func Sealed(stored string) bool { return strings.Contains(stored, ":") }

// Seal returns the value to store for secret, the key of adminID's app.
func (s *Sealer) Seal(secret, adminID string) string {
	if s == nil {
		return secret
	}
	return s.header + base64.StdEncoding.EncodeToString(s.aead.Seal(nil, nil, []byte(secret), s.bound(adminID)))
}

// Open returns the key stored for adminID. With an encryption key only a
// value sealed by that key for that administrator opens, never a plain one:
// the server encrypts those when it starts, before anybody can log in.
func (s *Sealer) Open(stored, adminID string) (string, error) {
	switch {
	case s == nil && Sealed(stored):
		return "", ErrNoSealKey
	case s == nil:
		return stored, nil
	case !Sealed(stored):
		return "", ErrNotSealed
	}
	body, ok := strings.CutPrefix(stored, s.header)
	if !ok {
		return "", ErrOtherKey
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", ErrTampered
	}
	secret, err := s.aead.Open(nil, nil, raw, s.bound(adminID))
	if err != nil {
		return "", ErrTampered
	}
	return string(secret), nil
}

// bound is what the tag covers besides the secret.
func (s *Sealer) bound(adminID string) []byte { return []byte(s.header + adminID) }
