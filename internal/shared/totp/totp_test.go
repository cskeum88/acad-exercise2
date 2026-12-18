package totp

import (
	"encoding/base32"
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfcKey is the SHA-1 key of the RFC 4226 and RFC 6238 test vectors.
var rfcKey = []byte("12345678901234567890")

// RFC 4226 Appendix D: HOTP values for counters 0..9.
func TestHOTPRFC4226Vectors(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for c, w := range want {
		if got := hotp(rfcKey, uint64(c), 6); got != w {
			t.Errorf("counter %d: %s, want %s", c, got, w)
		}
	}
}

// RFC 6238 Appendix B (SHA1 rows): 8-digit values, and the 6-digit codes
// apps show are their last 6 digits.
func TestTOTPRFC6238Vectors(t *testing.T) {
	secret := base32.StdEncoding.EncodeToString(rfcKey)
	vectors := []struct {
		unix int64
		want string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}
	for _, v := range vectors {
		step := Step(time.Unix(v.unix, 0))
		if got := hotp(rfcKey, uint64(step), 8); got != v.want {
			t.Errorf("T=%d: %s, want %s", v.unix, got, v.want)
		}
		code, err := Code(secret, step)
		if err != nil {
			t.Fatal(err)
		}
		if code != v.want[2:] {
			t.Errorf("T=%d: 6-digit code %s, want %s", v.unix, code, v.want[2:])
		}
		if got, ok := Verify(secret, v.want[2:], time.Unix(v.unix, 0), 0); !ok || got != step {
			t.Errorf("T=%d: Verify = %d %v, want step %d", v.unix, got, ok, step)
		}
	}
}

func TestNewSecret(t *testing.T) {
	a, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSecret()
	if len(a) != 32 || strings.ContainsAny(a, "=") {
		t.Fatalf("secret %q: want 32 Base32 characters without padding", a)
	}
	key, err := decode(a)
	if err != nil || len(key) != SecretBytes {
		t.Fatalf("secret decodes to %d bytes (%v), want %d", len(key), err, SecretBytes)
	}
	if a == b {
		t.Fatal("two secrets are equal")
	}
	// Apps show the key in groups and lower case; both are accepted.
	now := time.Unix(1_800_000_000, 0)
	code, _ := Code(a, Step(now))
	spaced := strings.ToLower(a[:4] + " " + a[4:])
	if _, ok := Verify(spaced, code, now, 0); !ok {
		t.Fatal("a key typed in lower case with spaces must work")
	}
}

func TestVerifyWindowAndReplay(t *testing.T) {
	secret, _ := NewSecret()
	now := time.Unix(1_800_000_015, 0) // inside a step
	cur := Step(now)
	codeAt := func(step int64) string {
		c, err := Code(secret, step)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	for _, d := range []int64{-1, 0, 1} {
		if got, ok := Verify(secret, codeAt(cur+d), now, 0); !ok || got != cur+d {
			t.Errorf("step %+d: got %d %v, want accepted as %d", d, got, ok, cur+d)
		}
	}
	for _, d := range []int64{-3, -2, 2, 3} {
		if _, ok := Verify(secret, codeAt(cur+d), now, 0); ok {
			t.Errorf("step %+d is outside the window but was accepted", d)
		}
	}

	// A code is accepted only for a step after the last used one.
	if _, ok := Verify(secret, codeAt(cur), now, cur); ok {
		t.Error("the code of the last used step was accepted again")
	}
	if _, ok := Verify(secret, codeAt(cur-1), now, cur); ok {
		t.Error("an older code was accepted after a newer one")
	}
	if got, ok := Verify(secret, codeAt(cur+1), now, cur); !ok || got != cur+1 {
		t.Errorf("the next step's code: %d %v, want accepted", got, ok)
	}
}

func TestVerifyRejectsMalformed(t *testing.T) {
	secret, _ := NewSecret()
	now := time.Unix(1_800_000_000, 0)
	code, _ := Code(secret, Step(now))
	for _, c := range []string{"", "12345", "1234567", "12345a", " " + code[1:], code + " ", "１２３４５６"} {
		if _, ok := Verify(secret, c, now, 0); ok {
			t.Errorf("%q accepted", c)
		}
	}
	if _, ok := Verify("not base32!", code, now, 0); ok {
		t.Error("a broken secret accepted a code")
	}
	if _, err := Code("", 1); err == nil {
		t.Error("an empty secret must be an error")
	}
}

func TestURI(t *testing.T) {
	raw := URI("JBSWY3DPEHPK3PXP", "admin 1")
	if !strings.HasPrefix(raw, "otpauth://totp/") || strings.Contains(raw, "+") {
		t.Fatalf("uri %q", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" {
		t.Fatalf("scheme %q host %q", u.Scheme, u.Host)
	}
	if u.Path != "/"+Issuer+":admin 1" {
		t.Errorf("label %q", u.Path)
	}
	if !strings.Contains(u.RawPath+u.EscapedPath(), "%EC%BA%A0%ED%8D%BC%EC%8A%A4%20") {
		t.Errorf("issuer in the label is not URL-encoded: %q", raw)
	}
	q := u.Query()
	want := map[string]string{"secret": "JBSWY3DPEHPK3PXP", "issuer": Issuer, "algorithm": "SHA1", "digits": "6", "period": "30"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
}
