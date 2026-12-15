// Package netguard stops user-supplied storage endpoints from reaching the
// API host's own network (SSRF, APL-250).
//
// A session's endpoint is chosen by the user who creates it, and every
// storage call, download and health probe is made from the API host. Without
// a guard an approved user — the read-only viewer role included — could point
// a session at a loopback, LAN or cloud-metadata address and read the
// response back through object download.
//
// Two layers:
//
//   - CheckURL validates an endpoint when a session is created: scheme, host,
//     and every address the host resolves to.
//   - Control is a net.Dialer Control func. It checks the address actually
//     being dialed, after DNS resolution and on every redirect hop, so a host
//     that resolves to a public address at create time and a private one later
//     (DNS rebinding), or a public endpoint that redirects inward, is refused.
//
// Private ranges the API legitimately uses (the LAN storage mappings in
// OB_STORAGE_INTERNAL_ENDPOINTS, plus OB_STORAGE_ALLOWED_PRIVATE) are
// allowlisted through Allow / AllowHosts at startup — configuration, not code.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrBlocked is wrapped by every refusal, so callers can errors.Is on it.
var ErrBlocked = errors.New("netguard: address not allowed")

// blockedPrefixes are the ranges no user-supplied endpoint may reach:
// loopback, RFC 1918 / ULA private, link-local (incl. 169.254.169.254),
// CGNAT, unspecified, multicast, reserved, documentation and the IPv6
// transition prefixes that can embed an IPv4 address.
var blockedPrefixes = func() []netip.Prefix {
	specs := []string{
		// IPv4
		"0.0.0.0/8",       // "this network", incl. 0.0.0.0
		"10.0.0.0/8",      // RFC 1918
		"100.64.0.0/10",   // CGNAT (RFC 6598)
		"127.0.0.0/8",     // loopback
		"169.254.0.0/16",  // link-local, incl. cloud metadata 169.254.169.254
		"172.16.0.0/12",   // RFC 1918
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"192.88.99.0/24",  // 6to4 relay anycast
		"192.168.0.0/16",  // RFC 1918
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"224.0.0.0/4",     // multicast
		"240.0.0.0/4",     // reserved, incl. 255.255.255.255
		// IPv6
		"::/96",          // unspecified, loopback, IPv4-compatible
		"::ffff:0:0/96",  // IPv4-mapped (Unmap normally handles these)
		"64:ff9b::/96",   // NAT64
		"64:ff9b:1::/48", // local-use NAT64
		"100::/64",       // discard-only
		"2001::/32",      // Teredo
		"2001:db8::/32",  // documentation
		"2002::/16",      // 6to4
		"fc00::/7",       // unique local (ULA)
		"fe80::/10",      // link-local
		"fec0::/10",      // site-local (deprecated)
		"ff00::/8",       // multicast
	}
	out := make([]netip.Prefix, 0, len(specs))
	for _, s := range specs {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

var (
	mu      sync.RWMutex
	allowed []netip.Prefix
)

// Blocked reports whether ip is in a range no user-supplied endpoint may
// reach, regardless of the allowlist. IPv4-mapped IPv6 addresses are judged
// as IPv4. An invalid address is blocked.
func Blocked(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap().WithZone("")
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Allowed reports whether the API may connect to ip: it is public, or it is
// on the allowlist.
func Allowed(ip netip.Addr) bool {
	if !Blocked(ip) {
		return true
	}
	ip = ip.Unmap().WithZone("")
	mu.RLock()
	defer mu.RUnlock()
	for _, p := range allowed {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// SetAllowed replaces the allowlist. Mostly for tests; production uses
// Allow / AllowHosts.
func SetAllowed(prefixes []netip.Prefix) {
	mu.Lock()
	allowed = append([]netip.Prefix(nil), prefixes...)
	mu.Unlock()
}

// Allow adds prefixes to the allowlist.
func Allow(prefixes ...netip.Prefix) {
	mu.Lock()
	allowed = append(allowed, prefixes...)
	mu.Unlock()
}

// AllowHosts allowlists each entry, which may be an IP, a CIDR, a URL or a
// hostname (resolved now; its current addresses are allowed). It returns one
// error per entry it could not use; the rest are still applied.
func AllowHosts(ctx context.Context, entries ...string) []error {
	var errs []error
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			Allow(p.Masked())
			continue
		}
		host := e
		if strings.Contains(e, "://") {
			u, err := url.Parse(e)
			if err != nil || u.Hostname() == "" {
				errs = append(errs, fmt.Errorf("netguard: allowlist entry %q is not a host, IP, CIDR or URL", raw))
				continue
			}
			host = u.Hostname()
		} else if h, _, err := net.SplitHostPort(e); err == nil {
			host = h
		}
		if ip, ok := ParseHostIP(host); ok {
			Allow(netip.PrefixFrom(ip, ip.BitLen()))
			continue
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			errs = append(errs, fmt.Errorf("netguard: allowlist host %q does not resolve: %v", host, err))
			continue
		}
		for _, ip := range ips {
			ip = ip.Unmap().WithZone("")
			Allow(netip.PrefixFrom(ip, ip.BitLen()))
		}
	}
	return errs
}

// ParseHostIP parses host as an IP address, accepting every form a C
// resolver (inet_aton) would: dotted decimal, but also decimal ("2130706433"),
// octal ("0177.0.0.1"), hex ("0x7f.1") and short forms ("127.1"). Brackets
// and IPv6 zones are stripped. Such forms are why a hostname that "isn't an
// IP" must not be trusted to be one.
func ParseHostIP(host string) (netip.Addr, bool) {
	h := strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if h == "" {
		return netip.Addr{}, false
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Unmap().WithZone(""), true
	}
	if i := strings.IndexByte(h, '%'); i >= 0 { // zone on a form ParseAddr rejected
		if ip, err := netip.ParseAddr(h[:i]); err == nil {
			return ip.Unmap(), true
		}
	}
	return parseLooseIPv4(h)
}

// parseLooseIPv4 implements inet_aton: 1–4 parts, each decimal, 0x-hex or
// 0-prefixed octal; the last part fills the remaining bytes.
func parseLooseIPv4(s string) (netip.Addr, bool) {
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		if p == "" {
			return netip.Addr{}, false
		}
		base, digits := 10, p
		switch {
		case len(p) > 2 && (p[:2] == "0x" || p[:2] == "0X"):
			base, digits = 16, p[2:]
		case len(p) > 1 && p[0] == '0':
			base, digits = 8, p[1:]
		}
		v, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[i] = v
	}
	var n uint64
	last := len(vals) - 1
	for i, v := range vals[:last] {
		if v > 0xff {
			return netip.Addr{}, false
		}
		n |= v << (8 * (3 - i))
	}
	if vals[last] >= 1<<(8*(4-last)) {
		return netip.Addr{}, false
	}
	n |= vals[last]
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), true
}

// Control is a net.Dialer Control func that refuses to connect to any address
// Allowed rejects. It sees the resolved IP being dialed, so it also covers
// redirects and DNS rebinding.
func Control(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: cannot parse dial address %q", ErrBlocked, address)
	}
	if !Allowed(ap.Addr()) {
		return fmt.Errorf("%w: %s is a private, loopback or link-local address", ErrBlocked, ap.Addr().Unmap())
	}
	return nil
}

// Dialer returns a net.Dialer with Control set.
func Dialer(timeout, keepAlive time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAlive: keepAlive, Control: Control}
}

// Transport returns an http.Transport that dials through Control. It never
// uses an environment proxy: a proxy would make the dial target the proxy,
// not the endpoint, and bypass the check.
func Transport(timeout time.Duration) *http.Transport {
	return &http.Transport{
		DialContext:           Dialer(timeout, 30*time.Second).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
}

// Resolver looks up a host's addresses. net.DefaultResolver satisfies it;
// tests substitute a fake.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// CheckURL validates a user-supplied storage endpoint: an http(s) URL with a
// host, not localhost, whose literal IP (in any inet_aton form) or every
// resolved address is Allowed. It fails closed when the host does not
// resolve. Control still applies at connect time; this is the early,
// user-facing check.
func CheckURL(ctx context.Context, r Resolver, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("endpoint must be a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("endpoint must use http or https")
	}
	if u.User != nil {
		return fmt.Errorf("endpoint must not contain credentials")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("endpoint must include a host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%w: endpoint must not point at localhost", ErrBlocked)
	}
	if ip, ok := ParseHostIP(host); ok {
		if !Allowed(ip) {
			return fmt.Errorf("%w: endpoint %s is a private, loopback or link-local address", ErrBlocked, ip)
		}
		return nil
	}
	if r == nil {
		r = net.DefaultResolver
	}
	ips, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("endpoint host %q does not resolve", host)
	}
	for _, ip := range ips {
		if !Allowed(ip) {
			return fmt.Errorf("%w: endpoint host %q resolves to a private, loopback or link-local address", ErrBlocked, host)
		}
	}
	return nil
}
