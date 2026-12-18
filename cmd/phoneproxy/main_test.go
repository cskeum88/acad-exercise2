package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

// The phone reaches the development server over https, with a certificate made
// for the address it typed; cookies and redirects pass through unchanged.
func TestPhoneReachesTheServerOverHTTPS(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Errorf("X-Forwarded-Proto = %q", r.Header.Get("X-Forwarded-Proto"))
		}
		http.SetCookie(w, &http.Cookie{Name: "state", Value: "s1"})
		http.Redirect(w, r, "/dev/schoolauth/login", http.StatusFound)
	}))
	defer app.Close()

	ip := netip.MustParseAddr("127.0.0.1")
	cert, err := selfSigned(ip, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h, err := proxy(app.URL)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewUnstartedServer(h)
	var out bytes.Buffer
	front.Config.ConnState = announce(&out)
	front.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	front.StartTLS()
	defer front.Close()

	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	client := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Get(front.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/dev/schoolauth/login" {
		t.Errorf("got %d to %q, want 302 to /dev/schoolauth/login", res.StatusCode, res.Header.Get("Location"))
	}
	if len(res.Cookies()) != 1 || res.Cookies()[0].Value != "s1" {
		t.Errorf("cookies = %v, want state=s1", res.Cookies())
	}
	if res2, err := client.Get(front.URL + "/"); err != nil {
		t.Error(err)
	} else {
		res2.Body.Close()
	}
	front.Close() // no more connections write to out
	if out.String() != "기기가 연결했습니다: 127.0.0.1\n" {
		t.Errorf("announced %q, want the device once", out.String())
	}
	if err := leaf.VerifyHostname("192.168.0.9"); err == nil {
		t.Error("the certificate must be only for the given address")
	}
}

func TestLanIP(t *testing.T) {
	cidr := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		return &net.IPNet{IP: ip, Mask: n.Mask}
	}
	got, err := lanIP([]net.Addr{cidr("127.0.0.1/8"), cidr("fe80::1/64"), cidr("203.0.113.5/24"), cidr("192.168.0.9/24")})
	if err != nil || got != "192.168.0.9" {
		t.Errorf("lanIP = %q, %v; want 192.168.0.9", got, err)
	}
	if got, err := lanIP([]net.Addr{cidr("127.0.0.1/8")}); err == nil {
		t.Errorf("lanIP without a private address = %q, want an error", got)
	}
}

func TestProxyRefusesAWrongTarget(t *testing.T) {
	for _, target := range []string{"", "127.0.0.1:8080", "ftp://127.0.0.1", "http://"} {
		if _, err := proxy(target); err == nil {
			t.Errorf("proxy(%q): want an error", target)
		}
	}
}
