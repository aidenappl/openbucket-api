package tools

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/aidenappl/openbucket-api/netguard"
)

func TestValidateEmail(t *testing.T) {
	tests := []struct {
		name    string
		email   string
		wantErr bool
	}{
		{"valid email", "test@example.com", false},
		{"valid with dots", "first.last@example.com", false},
		{"valid with plus", "user+tag@example.com", false},
		{"no @", "testexample.com", true},
		{"no domain", "test@", true},
		{"no user", "@example.com", true},
		{"empty", "", true},
		{"no tld", "test@example", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEmail(tt.email)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateEmail(%q) error = %v, wantErr %v", tt.email, err, tt.wantErr)
			}
		})
	}
}

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name     string
		password string
		wantErr  bool
	}{
		{"valid 8 chars", "password", false},
		{"valid long", "a-very-long-and-secure-password-123!", false},
		{"too short", "short", true},
		{"empty", "", true},
		{"exactly 8", "12345678", false},
		{"exactly 7", "1234567", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePassword(tt.password)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidatePassword(%q) error = %v, wantErr %v", tt.password, err, tt.wantErr)
			}
		})
	}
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

func TestValidateExternalURL(t *testing.T) {
	// The storage allowlist must not open these URLs up.
	netguard.SetAllowed([]netip.Prefix{netip.MustParsePrefix("10.15.10.0/24")})
	t.Cleanup(func() { netguard.SetAllowed(nil) })

	res := fakeResolver{
		"example.com":          {"93.184.215.14"},
		"auth.example.com":     {"104.21.89.77", "2606:4700:3030::ac43:9cf7"},
		"lan.example.com":      {"10.15.10.222"},
		"mixed.example.com":    {"104.21.89.77", "127.0.0.1"},
		"metadata.example.com": {"169.254.169.254"},
		"ula.example.com":      {"fd00::1"},
		"cgnat.example.com":    {"100.64.0.1"},
		"empty.example.com":    {},
	}
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"valid https", "https://example.com/callback", false},
		{"public IPv4 and IPv6", "https://auth.example.com/oauth/token", false},
		{"public literal IP", "https://93.184.215.14/x", false},
		{"empty", "", true},
		{"http not allowed", "http://example.com/callback", true},
		{"ftp not allowed", "ftp://example.com/file", true},
		{"credentials", "https://user:pw@example.com/", true},
		{"localhost blocked", "https://localhost/callback", true},
		{"localhost trailing dot", "https://localhost./callback", true},
		{"sub.localhost blocked", "https://a.localhost/callback", true},
		{"dot local blocked", "https://app.local/callback", true},
		{"dot internal blocked", "https://db.internal/callback", true},
		{"no host", "https:///path", true},
		{"does not resolve (fails closed)", "https://nowhere.example.com/", true},
		{"resolves to nothing", "https://empty.example.com/", true},
		{"resolves to allowlisted LAN storage", "https://lan.example.com/", true},
		{"one private answer among public", "https://mixed.example.com/", true},
		{"resolves to metadata", "https://metadata.example.com/", true},
		{"resolves to ULA", "https://ula.example.com/", true},
		{"resolves to CGNAT", "https://cgnat.example.com/", true},
		{"loopback", "https://127.0.0.1/", true},
		{"decimal loopback", "https://2130706433/", true},
		{"octal loopback", "https://0177.0.0.1/", true},
		{"hex loopback", "https://0x7f.0.0.1/", true},
		{"short loopback", "https://127.1/", true},
		{"IPv6 loopback", "https://[::1]/", true},
		{"IPv4-mapped loopback", "https://[::ffff:127.0.0.1]/", true},
		{"metadata literal", "https://169.254.169.254/latest/meta-data", true},
		{"allowlisted LAN literal", "https://10.15.10.222/", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateExternalURL(context.Background(), res, tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateExternalURL(%q) error = %v, wantErr %v", tt.url, err, tt.wantErr)
			}
		})
	}
}
