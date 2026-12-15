package netguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// fakeResolver answers from a fixed table; a missing host is a lookup error.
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

func resetAllowlist(t *testing.T) {
	t.Helper()
	SetAllowed(nil)
	t.Cleanup(func() { SetAllowed(nil) })
}

func TestBlocked(t *testing.T) {
	cases := []struct {
		ip      string
		blocked bool
	}{
		{"127.0.0.1", true},
		{"127.255.255.254", true},
		{"10.15.10.222", true},
		{"172.16.0.1", true},
		{"172.31.255.255", true},
		{"172.32.0.1", false},
		{"192.168.1.1", true},
		{"169.254.169.254", true}, // cloud metadata
		{"100.64.0.1", true},      // CGNAT
		{"0.0.0.0", true},
		{"224.0.0.1", true},
		{"255.255.255.255", true},
		{"198.18.0.1", true},
		{"8.8.8.8", false},
		{"104.21.0.1", false}, // Cloudflare
		{"::1", true},
		{"::", true},
		{"fe80::1", true},
		{"fc00::1", true},
		{"fd12:3456::1", true},
		{"::ffff:127.0.0.1", true},   // IPv4-mapped loopback
		{"::ffff:10.0.0.1", true},    // IPv4-mapped private
		{"::ffff:8.8.8.8", false},    // IPv4-mapped public
		{"64:ff9b::a9fe:a9fe", true}, // NAT64 of 169.254.169.254
		{"2002:7f00:1::", true},      // 6to4 of 127.0.0.1
		{"ff02::1", true},
		{"2606:4700::1111", false}, // public IPv6
	}
	for _, tc := range cases {
		t.Run(tc.ip, func(t *testing.T) {
			if got := Blocked(netip.MustParseAddr(tc.ip)); got != tc.blocked {
				t.Errorf("Blocked(%s) = %v, want %v", tc.ip, got, tc.blocked)
			}
		})
	}
	if !Blocked(netip.Addr{}) {
		t.Error("the zero Addr must be blocked")
	}
}

func TestParseHostIP(t *testing.T) {
	cases := []struct {
		host string
		want string // "" = not an IP
	}{
		{"127.0.0.1", "127.0.0.1"},
		{"2130706433", "127.0.0.1"},   // decimal
		{"0177.0.0.1", "127.0.0.1"},   // octal
		{"0x7f.0.0.1", "127.0.0.1"},   // hex
		{"0x7f000001", "127.0.0.1"},   // single hex
		{"127.1", "127.0.0.1"},        // short form
		{"10.1.258", "10.1.1.2"},      // last part fills
		{"017700000001", "127.0.0.1"}, // single octal
		{"0251.0376.0251.0376", "169.254.169.254"},
		{"[::1]", "::1"},
		{"::ffff:127.0.0.1", "127.0.0.1"},
		{"fe80::1%en0", "fe80::1"},
		{"127.0.0.1.", "127.0.0.1"},
		{"cdn.appleby.cloud", ""},
		{"256.0.0.1", ""},
		{"1.2.3.4.5", ""},
		{"0x", ""},
		{"089", ""}, // not valid octal
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.host, func(t *testing.T) {
			ip, ok := ParseHostIP(tc.host)
			if tc.want == "" {
				if ok {
					t.Errorf("ParseHostIP(%q) = %s, want not an IP", tc.host, ip)
				}
				return
			}
			if !ok || ip != netip.MustParseAddr(tc.want) {
				t.Errorf("ParseHostIP(%q) = (%s, %v), want %s", tc.host, ip, ok, tc.want)
			}
		})
	}
}

func TestCheckURL(t *testing.T) {
	resetAllowlist(t)
	res := fakeResolver{
		"cdn.appleby.cloud":   {"104.21.0.1", "2606:4700::1"},
		"internal.example":    {"10.0.0.5"},
		"mixed.example":       {"8.8.8.8", "192.168.0.10"},
		"metadata.example":    {"169.254.169.254"},
		"v6loopback.example":  {"::1"},
		"lan-storage.example": {"10.15.10.222"},
	}
	cases := []struct {
		url     string
		wantErr bool
		blocked bool // error wraps ErrBlocked
	}{
		{"https://cdn.appleby.cloud", false, false},
		{"http://cdn.appleby.cloud:8080/", false, false},
		{"https://8.8.8.8", false, false},
		{"https://[2606:4700::1111]", false, false},
		{"https://localhost", true, true},
		{"https://foo.localhost", true, true},
		{"http://127.0.0.1:9000", true, true},
		{"http://2130706433", true, true},
		{"http://0177.0.0.1", true, true},
		{"http://0x7f.1", true, true},
		{"http://127.1", true, true},
		{"http://[::1]:9000", true, true},
		{"http://[::ffff:127.0.0.1]", true, true},
		{"http://[fe80::1%25en0]", true, true},
		{"http://169.254.169.254/latest/meta-data", true, true},
		{"http://0251.0376.0251.0376", true, true},
		{"http://10.15.10.222:8080", true, true},
		{"https://internal.example", true, true},
		{"https://mixed.example", true, true},
		{"https://metadata.example", true, true},
		{"https://v6loopback.example", true, true},
		{"https://unresolvable.example", true, false}, // fails closed
		{"ftp://cdn.appleby.cloud", true, false},
		{"cdn.appleby.cloud", true, false}, // no scheme
		{"https://user:pw@cdn.appleby.cloud", true, false},
		{"https://", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			err := CheckURL(context.Background(), res, tc.url)
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckURL(%q) = %v, wantErr %v", tc.url, err, tc.wantErr)
			}
			if tc.blocked && !errors.Is(err, ErrBlocked) {
				t.Errorf("CheckURL(%q) error %v should wrap ErrBlocked", tc.url, err)
			}
		})
	}

	// An allowlisted LAN address passes, by IP and by a host resolving to it.
	Allow(netip.MustParsePrefix("10.15.10.222/32"))
	for _, u := range []string{"http://10.15.10.222:8080", "https://lan-storage.example"} {
		if err := CheckURL(context.Background(), res, u); err != nil {
			t.Errorf("allowlisted CheckURL(%q) = %v, want nil", u, err)
		}
	}
	// …but only that address.
	if err := CheckURL(context.Background(), res, "http://10.15.10.223"); !errors.Is(err, ErrBlocked) {
		t.Errorf("non-allowlisted neighbour: %v, want ErrBlocked", err)
	}
}

func TestAllowHosts(t *testing.T) {
	resetAllowlist(t)
	errs := AllowHosts(context.Background(),
		"http://10.15.10.222:8080", "10.20.0.0/16", "192.168.1.5", "fd00::7", " ", "http://")
	if len(errs) != 1 {
		t.Fatalf("AllowHosts errors = %v, want exactly 1 (the bad URL)", errs)
	}
	for ip, want := range map[string]bool{
		"10.15.10.222": true, "10.15.10.223": false, "10.20.99.1": true,
		"192.168.1.5": true, "192.168.1.6": false, "fd00::7": true, "127.0.0.1": false,
		"8.8.8.8": true,
	} {
		if got := Allowed(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Allowed(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestControl(t *testing.T) {
	resetAllowlist(t)
	cases := []struct {
		addr    string
		allowed bool
	}{
		{"8.8.8.8:443", true},
		{"127.0.0.1:80", false},
		{"[::1]:80", false},
		{"[::ffff:127.0.0.1]:80", false},
		{"169.254.169.254:80", false},
		{"10.0.0.1:9000", false},
		{"not-an-address", false},
	}
	for _, tc := range cases {
		err := Control("tcp", tc.addr, nil)
		if (err == nil) != tc.allowed {
			t.Errorf("Control(%q) = %v, want allowed=%v", tc.addr, err, tc.allowed)
		}
		if err != nil && !errors.Is(err, ErrBlocked) {
			t.Errorf("Control(%q) error %v should wrap ErrBlocked", tc.addr, err)
		}
	}
}

// guardedClient is an http.Client over Transport, as the storage code uses.
func guardedClient() *http.Client {
	return &http.Client{Transport: Transport(2 * time.Second), Timeout: 5 * time.Second}
}

// TestTransport_RefusesLoopbackAndRebinding dials a real loopback server.
// A hostname that resolves to loopback (as after DNS rebinding) is refused
// at connect time even though nothing checked it beforehand.
func TestTransport_RefusesLoopbackAndRebinding(t *testing.T) {
	resetAllowlist(t)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = io.WriteString(w, "internal secret")
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	for _, u := range []string{
		srv.URL,                    // 127.0.0.1 literal
		"http://localhost:" + port, // resolves to loopback at dial time
		"http://[::ffff:127.0.0.1]:" + port,
	} {
		resp, err := guardedClient().Get(u)
		if err == nil {
			resp.Body.Close()
			t.Errorf("GET %s succeeded, want refused", u)
			continue
		}
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("GET %s error %v should wrap ErrBlocked", u, err)
		}
	}
	if hits != 0 {
		t.Errorf("loopback server was reached %d times", hits)
	}

	// Allowlisting loopback (as a LAN mapping would be) lets it through.
	Allow(netip.MustParsePrefix("127.0.0.1/32"))
	resp, err := guardedClient().Get(srv.URL)
	if err != nil {
		t.Fatalf("allowlisted GET: %v", err)
	}
	resp.Body.Close()
	if hits != 1 {
		t.Errorf("hits = %d, want 1", hits)
	}
}

// TestTransport_RefusesRedirectToPrivate: an allowed upstream redirects to a
// blocked address; the redirect hop is refused at dial time.
func TestTransport_RefusesRedirectToPrivate(t *testing.T) {
	resetAllowlist(t)
	var internalHits int
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHits++
	}))
	defer internal.Close()
	_, internalPort, _ := net.SplitHostPort(strings.TrimPrefix(internal.URL, "http://"))

	// The "public" upstream must be reachable, so it listens on IPv6
	// loopback and exactly that address is allowlisted; it redirects to the
	// still-blocked IPv4 loopback.
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("cannot listen on [::1]: %v", err)
	}
	public := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:"+internalPort+"/secret", http.StatusFound)
	}))
	public.Listener.Close()
	public.Listener = ln
	public.Start()
	defer public.Close()
	Allow(netip.MustParsePrefix("::1/128"))

	resp, err := guardedClient().Get(public.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("redirect to a private address was followed")
	}
	if !errors.Is(err, ErrBlocked) {
		t.Errorf("error %v should wrap ErrBlocked", err)
	}
	if internalHits != 0 {
		t.Errorf("internal server reached %d times via redirect", internalHits)
	}
}
