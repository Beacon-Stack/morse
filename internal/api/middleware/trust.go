package middleware

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// NetworkTrust is server-side configuration (not user-editable from the UI)
// that decides when the no-login "local address" bypass may apply.
type NetworkTrust struct {
	// TrustedProxies are reverse proxies in front of Morse. A request whose
	// direct peer is one of them must say who the real client is
	// (X-Forwarded-For and friends); if it doesn't, the client is treated
	// as remote, because a proxy that forwards internet traffic without
	// those headers would otherwise make every visitor look local.
	TrustedProxies []netip.Prefix
	// AllowedHosts are extra Host names (besides IPs, localhost, single-
	// label names and private suffixes) under which the local bypass may
	// apply, for example "morse.home.example.com" on split-horizon DNS.
	AllowedHosts []string
}

// ParseNetworkTrust builds a NetworkTrust from config strings. Each proxy
// is a CIDR ("172.18.0.0/16") or a single IP ("10.0.0.2").
func ParseNetworkTrust(proxies, hosts []string) (NetworkTrust, error) {
	var t NetworkTrust
	for _, p := range proxies {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.Contains(p, "/") {
			pfx, err := netip.ParsePrefix(p)
			if err != nil {
				return NetworkTrust{}, fmt.Errorf("server.trusted_proxies: %q is not an IP or CIDR", p)
			}
			t.TrustedProxies = append(t.TrustedProxies, pfx.Masked())
			continue
		}
		ip, err := netip.ParseAddr(p)
		if err != nil {
			return NetworkTrust{}, fmt.Errorf("server.trusted_proxies: %q is not an IP or CIDR", p)
		}
		ip = ip.Unmap()
		t.TrustedProxies = append(t.TrustedProxies, netip.PrefixFrom(ip, ip.BitLen()))
	}
	for _, h := range hosts {
		if h = normalizeHost(h); h != "" {
			t.AllowedHosts = append(t.AllowedHosts, h)
		}
	}
	return t, nil
}

func (t NetworkTrust) isTrustedProxy(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range t.TrustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// localBypassAllowed reports whether r may use the no-login local bypass:
// the client must be on a local address (see clientIsLocalWith), and the
// browser must have addressed Morse by a name nobody on the internet can
// point at a LAN IP (see hostAllowsLocal).
func (t NetworkTrust) localBypassAllowed(r *http.Request) bool {
	return hostAllowsLocal(r.Host, t.AllowedHosts) && clientIsLocalWith(r, t)
}

// clientIsLocalWith is clientIsLocal plus the trusted-proxy rule: when the
// direct peer is a configured proxy, it must report the client address.
func clientIsLocalWith(r *http.Request, t NetworkTrust) bool {
	if peer, ok := parseIP(r.RemoteAddr); ok && t.isTrustedProxy(peer) && len(forwardedFor(r)) == 0 {
		return false
	}
	return clientIsLocal(r)
}

// privateSuffixes are DNS suffixes reserved for local use, which nobody
// can register publicly and so can't use for DNS rebinding.
var privateSuffixes = []string{".local", ".lan", ".home.arpa", ".internal", ".localhost"}

// hostAllowsLocal reports whether the request's Host is one under which the
// local bypass may apply. This is the DNS-rebinding defence: an attacker's
// page at http://evil.example:8585 can re-point evil.example at a LAN IP,
// but the browser keeps sending "Host: evil.example", which fails here.
// It also means a reverse proxy reached through a real domain name never
// gets the bypass, even if it hides the client's address.
func hostAllowsLocal(host string, allowed []string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	if h == "localhost" || !strings.Contains(h, ".") {
		return true
	}
	for _, s := range privateSuffixes {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	for _, a := range allowed {
		if h == a {
			return true
		}
	}
	return false
}

// normalizeHost lowercases a Host header value and strips the port, IPv6
// brackets and a trailing dot.
func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	h = strings.TrimSuffix(h, ".")
	return strings.ToLower(h)
}

// clientAddr is the address used to rate-limit a client: the direct peer,
// or, when that peer is a trusted proxy, the last address it reported.
func clientAddr(r *http.Request, t NetworkTrust) string {
	peer, ok := parseIP(r.RemoteAddr)
	if !ok {
		return r.RemoteAddr
	}
	if t.isTrustedProxy(peer) {
		if f := forwardedFor(r); len(f) > 0 {
			if ip, ok := parseIP(f[len(f)-1]); ok {
				return ip.Unmap().String()
			}
		}
	}
	return peer.Unmap().String()
}
