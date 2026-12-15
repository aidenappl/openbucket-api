package routers

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"testing"

	"github.com/aidenappl/openbucket-api/netguard"
)

// The fake storage servers in this package's tests listen on IPv4 loopback,
// which netguard blocks by default; allowlist it the way production
// allowlists the LAN storage mappings.
var testAllowlist = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}

func TestMain(m *testing.M) {
	netguard.SetAllowed(testAllowlist)
	os.Exit(m.Run())
}

type fakeResolver map[string][]string

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	addrs, ok := f[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

func TestValidateSessionEndpoint(t *testing.T) {
	netguard.SetAllowed(nil)
	t.Cleanup(func() { netguard.SetAllowed(testAllowlist) })

	res := fakeResolver{
		"cdn.appleby.cloud":  {"104.21.0.1"},
		"cdn.trailblaze.to":  {"172.67.0.1"},
		"s3.example.com":     {"52.0.0.1"},
		"rebind.example.com": {"10.0.0.7"},
		"evil.registered":    {"127.0.0.1"},
	}
	registered := []string{"https://cdn.appleby.cloud", "cdn.trailblaze.to", "https://evil.registered"}

	cases := []struct {
		name     string
		endpoint string
		admin    bool
		wantErr  bool
	}{
		{"viewer: registered instance", "https://cdn.appleby.cloud", false, false},
		{"viewer: registered, trailing slash and case", "HTTPS://CDN.APPLEBY.CLOUD/", false, false},
		{"viewer: registered bare host", "https://cdn.trailblaze.to", false, false},
		{"viewer: bare host of a registered instance", "cdn.trailblaze.to", false, false},
		{"viewer: unregistered public endpoint", "https://s3.example.com", false, true},
		{"viewer: loopback", "http://127.0.0.1:9000", false, true},
		{"viewer: metadata", "http://169.254.169.254", false, true},
		{"viewer: LAN", "http://10.15.10.222:8080", false, true},
		{"viewer: decimal loopback", "http://2130706433", false, true},
		{"viewer: registered but resolves private", "https://evil.registered", false, true},
		{"admin: unregistered public endpoint", "https://s3.example.com", true, false},
		{"admin: loopback", "http://127.0.0.1:9000", true, true},
		{"admin: IPv6 loopback", "http://[::1]:9000", true, true},
		{"admin: IPv4-mapped loopback", "http://[::ffff:7f00:1]", true, true},
		{"admin: octal loopback", "http://0177.0.0.1", true, true},
		{"admin: ULA", "http://[fd00::1]", true, true},
		{"admin: resolves private", "https://rebind.example.com", true, true},
		{"admin: does not resolve", "https://nowhere.example.com", true, true},
		{"admin: not http", "file:///etc/passwd", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSessionEndpoint(context.Background(), res, tc.endpoint, tc.admin, registered)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateSessionEndpoint(%q, admin=%v) = %v, wantErr %v", tc.endpoint, tc.admin, err, tc.wantErr)
			}
		})
	}
}
