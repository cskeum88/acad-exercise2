// Command phoneproxy lets a real phone on the same Wi-Fi open the development
// server. Phone browsers allow the camera (QR) and the location only on https
// pages (AD-CON004), so it serves https with a throwaway self-signed
// certificate and passes everything on to the server on this computer.
// Development only: in production Caddy ends https (step 9).
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"sync"
	"time"

	"campusmobility/internal/adapter/clock"
)

func main() {
	target := flag.String("target", "http://127.0.0.1:8080", "development server (user screen)")
	ip := flag.String("ip", "", "address of this computer on the Wi-Fi; empty: find it")
	port := flag.Int("port", 8443, "https port for the phone")
	flag.Parse()
	if err := run(*target, *ip, *port); err != nil {
		fmt.Fprintln(os.Stderr, "휴대폰 연결을 시작하지 못했습니다:", err)
		os.Exit(1)
	}
}

func run(target, ip string, port int) error {
	if ip == "" {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return err
		}
		if ip, err = lanIP(addrs); err != nil {
			return err
		}
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return err
	}
	cert, err := selfSigned(addr, clock.System{}.Now())
	if err != nil {
		return err
	}
	handler, err := proxy(target)
	if err != nil {
		return err
	}
	srv := &http.Server{
		// Only the Wi-Fi address, not every interface.
		Addr:              netip.AddrPortFrom(addr, uint16(port)).String(),
		Handler:           handler,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ConnState:         announce(os.Stdout),
	}
	fmt.Printf("휴대폰에서 여세요: https://%s  (같은 와이파이, %s 로 넘김)\n", srv.Addr, target)
	fmt.Println("인증서 경고가 나오면 안드로이드는 '고급 → 계속', 아이폰은 '자세히 보기 → 웹사이트 방문'을 누르세요. 끄려면 Ctrl+C.")
	fmt.Println("켜 둔 동안은 같은 와이파이의 다른 기기도 개발 서버를 열 수 있습니다.")
	return srv.ListenAndServeTLS("", "")
}

// announce prints each device once, when it first connects. It tells a phone
// that never got here (another network) from one stuck at the certificate warning.
func announce(w io.Writer) func(net.Conn, http.ConnState) {
	var seen sync.Map
	return func(c net.Conn, st http.ConnState) {
		host, _, err := net.SplitHostPort(c.RemoteAddr().String())
		if err != nil || st != http.StateNew {
			return
		}
		if _, old := seen.LoadOrStore(host, true); !old {
			fmt.Fprintln(w, "기기가 연결했습니다:", host)
		}
	}
}

// proxy passes requests on to the development server.
func proxy(target string) (http.Handler, error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("-target %q must look like http://127.0.0.1:8080", target)
	}
	return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(u)
		r.SetXForwarded()
	}}, nil
}

// lanIP picks the first private IPv4 address of this computer.
func lanIP(addrs []net.Addr) (string, error) {
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err == nil && p.Addr().Is4() && p.Addr().IsPrivate() {
			return p.Addr().String(), nil
		}
	}
	return "", errors.New("와이파이 주소를 찾지 못했습니다. -ip 로 직접 알려 주세요")
}

// selfSigned makes a certificate for this address. It lives only in memory.
func selfSigned(ip netip.Addr, now time.Time) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "campusmobility development"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{ip.AsSlice()},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
