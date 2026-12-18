package totp

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// newKey makes a key for one test; nothing key-shaped is written down.
func newKey(t *testing.T, bytes int) string {
	t.Helper()
	b := make([]byte, bytes)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func newSealer(t *testing.T) *Sealer {
	t.Helper()
	s, err := NewSealer(newKey(t, SealKeyBytes))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealThenOpen(t *testing.T) {
	s := newSealer(t)
	secret, _ := NewSecret()
	a, b := s.Seal(secret, "kim"), s.Seal(secret, "kim")
	for _, v := range []string{a, b} {
		if !strings.HasPrefix(v, "v1:") || !Sealed(v) {
			t.Fatalf("stored value %q has no version", v)
		}
		if strings.Contains(v, secret) {
			t.Fatal("the stored value holds the plain key")
		}
		if got, err := s.Open(v, "kim"); err != nil || got != secret {
			t.Fatalf("open: %q %v, want the key back", got, err)
		}
	}
	if a == b {
		t.Error("the same key sealed twice looks the same")
	}
	// What is stored is really AES-256-GCM output: nonce 12, the key, tag 16.
	raw, err := base64.StdEncoding.DecodeString(a[strings.LastIndex(a, ":")+1:])
	if err != nil || len(raw) != 12+len(secret)+16 {
		t.Errorf("%d bytes (%v), want %d", len(raw), err, 12+len(secret)+16)
	}
}

func TestOpenRefuses(t *testing.T) {
	s, other := newSealer(t), newSealer(t)
	secret, _ := NewSecret()
	v := s.Seal(secret, "kim")
	body := v[strings.LastIndex(v, ":")+1:]
	raw, _ := base64.StdEncoding.DecodeString(body)
	raw[len(raw)-1] ^= 1
	flipped := v[:len(v)-len(body)] + base64.StdEncoding.EncodeToString(raw)

	for name, tt := range map[string]struct {
		s      *Sealer
		stored string
		admin  string
		want   error
	}{
		"copied to another administrator": {s, v, "lee", ErrTampered},
		"an ID that begins the same":      {s, v, "kim2", ErrTampered},
		"another key":                     {other, v, "kim", ErrOtherKey},
		"another key under this key's id": {other, other.header + body, "kim", ErrTampered},
		"a later version":                 {s, "v2" + strings.TrimPrefix(v, "v1"), "kim", ErrOtherKey},
		"one bit changed":                 {s, flipped, "kim", ErrTampered},
		"cut short":                       {s, v[:len(v)-8], "kim", ErrTampered},
		"nothing after the header":        {s, s.header, "kim", ErrTampered},
		"not base64":                      {s, s.header + "***", "kim", ErrTampered},
		"plain although there is a key":   {s, secret, "kim", ErrNotSealed},
		"empty":                           {s, "", "kim", ErrNotSealed},
		"encrypted and no key":            {nil, v, "kim", ErrNoSealKey},
	} {
		got, err := tt.s.Open(tt.stored, tt.admin)
		if !errors.Is(err, tt.want) || got != "" {
			t.Errorf("%s: %q %v, want %v", name, got, err, tt.want)
		}
		if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), body)) {
			t.Errorf("%s: the error repeats the value: %v", name, err)
		}
	}
}

// Without a key (development only) values are stored as they are.
func TestNoKeyStoresPlain(t *testing.T) {
	var s *Sealer
	secret, _ := NewSecret()
	if v := s.Seal(secret, "kim"); v != secret || Sealed(v) {
		t.Fatalf("stored %q, want the key as it is", v)
	}
	if got, err := s.Open(secret, "kim"); err != nil || got != secret {
		t.Fatalf("open: %q %v", got, err)
	}
}

func TestNewSealerKey(t *testing.T) {
	for name, key := range map[string]string{
		"missing":            "",
		"31 bytes":           newKey(t, SealKeyBytes-1),
		"33 bytes":           newKey(t, SealKeyBytes+1),
		"16 bytes (AES-128)": newKey(t, 16),
		"not base64":         "!" + newKey(t, SealKeyBytes)[1:],
		"hexadecimal":        strings.Repeat("0f", SealKeyBytes),
	} {
		s, err := NewSealer(key)
		if !errors.Is(err, ErrSealKey) || s != nil {
			t.Errorf("%s: %v %v, want it refused", name, s, err)
		}
		if key != "" && err != nil && strings.Contains(err.Error(), key) {
			t.Errorf("%s: the error repeats the key", name)
		}
	}
	if _, err := NewSealer(newKey(t, SealKeyBytes)); err != nil {
		t.Errorf("32 bytes: %v", err)
	}
}
