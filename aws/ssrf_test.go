package aws

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"

	"github.com/aidenappl/openbucket-api/netguard"
)

// The fake storage servers in this package listen on IPv4 loopback, which
// netguard blocks by default; allowlist it the way production allowlists the
// LAN storage mappings. IPv6 loopback stays blocked for the SSRF tests.
func TestMain(m *testing.M) {
	netguard.SetAllowed([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	os.Exit(m.Run())
}

// internalServer listens on IPv6 loopback (not allowlisted) and counts hits.
func internalServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated><KeyCount>0</KeyCount></ListBucketResult>`))
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &hits
}

// TestStorageRefusesPrivateEndpoint: a session pointing at a private address
// (APL-250) never reaches it.
func TestStorageRefusesPrivateEndpoint(t *testing.T) {
	srv, hits := internalServer(t)
	_, _, err := ListContents(sessionContext(srv.URL), "b", "", "")
	if err == nil || !errors.Is(err, netguard.ErrBlocked) {
		t.Fatalf("ListContents on a private endpoint: err = %v, want netguard.ErrBlocked", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("internal server reached %d times", n)
	}
}

// TestStorageRefusesRedirectToPrivate: an allowed endpoint that redirects to
// a private address is refused at the redirect hop.
func TestStorageRefusesRedirectToPrivate(t *testing.T) {
	internal, hits := internalServer(t)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)

	_, _, err := ListContents(sessionContext(redirector.URL), "b", "", "")
	if err == nil {
		t.Fatal("redirect to a private address was followed")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("internal server reached %d times via redirect", n)
	}
}
