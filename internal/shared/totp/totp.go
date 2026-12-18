// Package totp is the phone authenticator app check for administrators
// (architecture.md 5.2 관리자 리스너: 휴대폰 인증 앱으로 한 번 더 확인).
// It implements RFC 6238 TOTP with HMAC-SHA1, 30-second steps and 6 digits,
// which every common authenticator app understands.
//
// It is pure computation: the caller passes the time from the clock port and
// remembers the last accepted step, so a code is never accepted twice.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Period is the length of one time step.
	Period = 30 * time.Second
	// Digits is the length of a code.
	Digits = 6
	// SecretBytes is the length of a generated key (160 bits, RFC 4226 recommendation).
	SecretBytes = 20
	// Issuer is the name the authenticator app shows above the code.
	Issuer = "캠퍼스 자전거"
	// Skew is how many steps before and after the current one are accepted,
	// for phones whose clock is a little off.
	Skew = 1
)

// ErrSecret means the Base32 key cannot be decoded.
var ErrSecret = errors.New("totp: invalid secret")

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random 20-byte key in Base32 without padding (32
// characters), the form authenticator apps accept for manual entry.
func NewSecret() (string, error) {
	b := make([]byte, SecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("totp: random: %w", err)
	}
	return b32.EncodeToString(b), nil
}

// Step returns the time step t falls in.
func Step(t time.Time) int64 {
	return t.Unix() / int64(Period/time.Second)
}

// Code returns the 6-digit code of secret for step.
func Code(secret string, step int64) (string, error) {
	key, err := decode(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, uint64(step), Digits), nil
}

// Verify checks code against the steps around now (now-1 .. now+1) and
// returns the step it matched. Only a step strictly greater than lastStep is
// accepted, so a code that was used once is refused even within its window.
// The caller stores the returned step as the new lastStep.
func Verify(secret, code string, now time.Time, lastStep int64) (int64, bool) {
	if len(code) != Digits || strings.Trim(code, "0123456789") != "" {
		return 0, false
	}
	key, err := decode(secret)
	if err != nil {
		return 0, false
	}
	cur := Step(now)
	for step := cur - Skew; step <= cur+Skew; step++ {
		if step <= lastStep {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(step), Digits)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// URI returns the otpauth:// address an authenticator app reads from a QR
// code (Key Uri Format), with the issuer and account URL-encoded.
func URI(secret, account string) string {
	label := url.PathEscape(Issuer) + ":" + url.PathEscape(account)
	q := url.Values{
		"secret":    {secret},
		"issuer":    {Issuer},
		"algorithm": {"SHA1"},
		"digits":    {fmt.Sprint(Digits)},
		"period":    {fmt.Sprint(int(Period / time.Second))},
	}
	// Spaces as %20: some apps show a literal "+" otherwise. A literal "+"
	// is already %2B after Encode, so this replaces only spaces.
	return "otpauth://totp/" + label + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

func decode(secret string) ([]byte, error) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimRight(secret, "="), " ", ""))
	key, err := b32.DecodeString(s)
	if err != nil || len(key) == 0 {
		return nil, ErrSecret
	}
	return key, nil
}

// hotp is RFC 4226: HMAC-SHA1 of the counter, dynamically truncated.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}
