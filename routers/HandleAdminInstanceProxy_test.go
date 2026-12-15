package routers

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aidenappl/openbucket-api/structs"
)

// internalInstance listens on IPv6 loopback, which netguard blocks (this
// package's TestMain only allowlists 127.0.0.1), and counts hits.
func internalInstance(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("internal secret"))
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &hits
}

func proxyTo(t *testing.T, endpoint, path string) *httptest.ResponseRecorder {
	t.Helper()
	inst := &structs.Instance{ID: 1, Name: "test", Endpoint: endpoint, AdminToken: "t-" + t.Name(), Active: true}
	req := httptest.NewRequest(http.MethodGet, "/admin/instances/1/proxy/"+path+"?q=1", nil)
	rr := httptest.NewRecorder()
	proxyToInstance(rr, req, inst, path)
	return rr
}

func TestInstanceProxyForwardsToAllowedInstance(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("hello"))
	}))
	t.Cleanup(srv.Close)

	rr := proxyTo(t, srv.URL+"/", "stats")
	if rr.Code != http.StatusTeapot || rr.Body.String() != "hello" || rr.Header().Get("X-Upstream") != "yes" {
		t.Fatalf("got %d %q %v, want 418 hello with the upstream header", rr.Code, rr.Body.String(), rr.Header())
	}
	if gotPath != "/admin/stats" || gotQuery != "q=1" || !strings.HasPrefix(gotAuth, "Bearer t-") {
		t.Errorf("upstream saw path=%q query=%q auth set=%v", gotPath, gotQuery, gotAuth != "")
	}
}

// TestInstanceProxyRefusesPrivateAddresses (APL-686): an instance endpoint on
// a non-allowlisted private address is never dialed, directly or through a
// redirect from an allowed one.
func TestInstanceProxyRefusesPrivateAddresses(t *testing.T) {
	internal, hits := internalInstance(t)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	for _, tc := range []struct{ name, endpoint string }{
		{"direct", internal.URL},
		{"redirect to private", redirector.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := proxyTo(t, tc.endpoint, "stats")
			if rr.Code != http.StatusBadGateway {
				t.Errorf("status %d, want 502: %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "internal secret") {
				t.Error("the internal response reached the caller")
			}
		})
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("internal server reached %d times", n)
	}
}
