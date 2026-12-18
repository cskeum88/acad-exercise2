package wiring

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

const forwardedFor = "X-Forwarded-For"

// unknownAddr stands for the address of a client that the server cannot tell.
// It is not an address, so the admin allow list refuses it.
const unknownAddr = "unknown"

// clientAddrs puts the address of the client into every request's RemoteAddr.
// Behind the reverse proxy (Caddy, on the same computer) the connection
// itself comes from the proxy for everybody, so the allow list and the audit
// log would see one address for all.
//
// Only a proxy in trusted is believed, and only the last address it wrote:
// the ones before it come from the client, who can write anything there. A
// request from the proxy that names no client gets unknownAddr. Requests
// from anybody else keep their own address, whatever header they carry.
func clientAddrs(trusted []netip.Addr, next http.Handler) http.Handler {
	if len(trusted) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peer, ok := peerAddr(r); ok && slices.Contains(trusted, peer) {
			r = withRemoteAddr(r, lastForwarded(r.Header))
		}
		next.ServeHTTP(w, r)
	})
}

// refuseUnnamedProxy protects the admin listener of a server that stands
// behind a proxy while TRUSTED_PROXIES is not set. Every visitor would then
// seem to be the proxy, this computer, which the allow list of a development
// server lets in. Such a request is refused as one from nowhere.
func refuseUnnamedProxy(trusted []netip.Addr, next http.Handler) http.Handler {
	if len(trusted) > 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(forwardedFor)) > 0 {
			r = withRemoteAddr(r, unknownAddr)
		}
		next.ServeHTTP(w, r)
	})
}

func peerAddr(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	return ap.Addr().Unmap(), err == nil
}

// lastForwarded returns the last address of the header, or unknownAddr.
func lastForwarded(h http.Header) string {
	all := strings.Join(h.Values(forwardedFor), ",")
	a, err := netip.ParseAddr(strings.TrimSpace(all[strings.LastIndex(all, ",")+1:]))
	if err != nil {
		return unknownAddr
	}
	return a.Unmap().String()
}

func withRemoteAddr(r *http.Request, addr string) *http.Request {
	c := *r // a handler must not change the request it was given
	c.RemoteAddr = addr
	return &c
}
