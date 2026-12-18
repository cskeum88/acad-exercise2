package hooksig

import (
	"errors"
	"testing"
	"time"
)

func TestVerify(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	body := []byte(`{"bikeId":"B001"}`)
	good := Sign(secret, now, body)

	cases := []struct {
		name   string
		header string
		body   []byte
		now    time.Time
		want   error
	}{
		{"valid", good, body, now, nil},
		{"valid within tolerance", good, body, now.Add(4 * time.Minute), nil},
		{"other body", good, []byte(`{"bikeId":"B002"}`), now, ErrMismatch},
		{"other secret", Sign([]byte("another-secret-another-secret-xx"), now, body), body, now, ErrMismatch},
		{"too old", good, body, now.Add(6 * time.Minute), ErrExpired},
		{"from the future", good, body, now.Add(-6 * time.Minute), ErrExpired},
		{"empty", "", body, now, ErrMalformed},
		{"no timestamp", "v1=abc", body, now, ErrMalformed},
		{"bad timestamp", "t=abc,v1=abc", body, now, ErrMalformed},
		{"no equals", "t", body, now, ErrMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Verify(secret, c.header, c.body, c.now, 5*time.Minute)
			if !errors.Is(err, c.want) {
				t.Fatalf("Verify = %v, want %v", err, c.want)
			}
		})
	}
}
