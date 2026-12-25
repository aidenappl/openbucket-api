package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	monitor "github.com/aidenappl/go-monitor"
	"github.com/aidenappl/openbucket-api/responder"
	"github.com/gorilla/mux"
)

// testRouter mounts the production chain (Logging → Recover → Gzip) on a mux
// router, with the unmatched handlers wrapped as main.go does.
func testRouter() *mux.Router {
	r := mux.NewRouter()
	chain := []mux.MiddlewareFunc{LoggingMiddleware, RecoverMiddleware, GzipMiddleware}
	r.Use(chain...)
	r.NotFoundHandler = Wrap(http.NotFoundHandler(), chain...)
	r.MethodNotAllowedHandler = Wrap(MethodNotAllowed(), chain...)
	r.HandleFunc("/core/v1/{sessionId}/object", func(w http.ResponseWriter, r *http.Request) {
		SetUser(w, 42)
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	r.HandleFunc("/core/v1/{sessionId}/folder", func(w http.ResponseWriter, r *http.Request) {
		responder.SendError(w, http.StatusBadRequest, "invalid folder")
	}).Methods(http.MethodPost)
	r.HandleFunc("/core/v1/{sessionId}/contents", func(w http.ResponseWriter, r *http.Request) {
		responder.SendError(w, http.StatusInternalServerError, "list failed", errors.New("storage timeout"))
	}).Methods(http.MethodGet)
	r.HandleFunc("/core/v1/{sessionId}/boom", func(w http.ResponseWriter, r *http.Request) {
		panic("nil map")
	}).Methods(http.MethodGet)
	r.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	return r
}

func eventData(t *testing.T, e monitor.Event) map[string]any {
	t.Helper()
	d, ok := e.Data.(map[string]any)
	if !ok {
		t.Fatalf("event data is %T, want map", e.Data)
	}
	return d
}

func TestRequestEndEvent(t *testing.T) {
	tests := []struct {
		name, method, path string
		wantStatus         int
		wantLevel          string
		wantRoute          string
		wantUser           string
		wantError          string
	}{
		{"success is info, attributed to the user", http.MethodGet, "/core/v1/7/object?key=secret/a.txt", 200, monitor.LevelInfo, "/core/v1/{sessionId}/object", "42", ""},
		{"4xx is a warning with the reason", http.MethodPost, "/core/v1/7/folder", 400, monitor.LevelWarn, "/core/v1/{sessionId}/folder", "", ""},
		{"5xx is an error with the cause", http.MethodGet, "/core/v1/7/contents", 500, monitor.LevelError, "/core/v1/{sessionId}/contents", "", "storage timeout"},
		{"unmatched path is info, never its raw path", http.MethodGet, "/wp-admin/x.php", 404, monitor.LevelInfo, UnmatchedRoute, "", ""},
		{"wrong method is a warning", http.MethodDelete, "/core/v1/7/object", 405, monitor.LevelWarn, UnmatchedRoute, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := monitor.StartRecording()
			defer rec.Stop()
			w := httptest.NewRecorder()
			testRouter().ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, nil))
			if w.Code != tt.wantStatus {
				t.Fatalf("status %d, want %d", w.Code, tt.wantStatus)
			}
			evs := rec.Named("http.request.end")
			if len(evs) != 1 {
				t.Fatalf("%d http.request.end events, want 1", len(evs))
			}
			e := evs[0]
			d := eventData(t, e)
			if e.Level != tt.wantLevel || d["path"] != tt.wantRoute {
				t.Fatalf("level %s path %v, want %s %s", e.Level, d["path"], tt.wantLevel, tt.wantRoute)
			}
			if e.UserID != tt.wantUser {
				t.Fatalf("user %q, want %q", e.UserID, tt.wantUser)
			}
			if e.RequestID == "" || e.RequestID != w.Header().Get("X-Request-ID") {
				t.Fatalf("request id %q, header %q", e.RequestID, w.Header().Get("X-Request-ID"))
			}
			if tt.wantError != "" && d["error"] != tt.wantError {
				t.Fatalf("error %v, want %q", d["error"], tt.wantError)
			}
			if _, ok := d["request_path"]; ok == (tt.wantRoute == UnmatchedRoute) {
				t.Fatalf("request_path present=%v for route %s", ok, tt.wantRoute)
			}
		})
	}
}

func TestRequestEndKeepsValidInboundID(t *testing.T) {
	rec := monitor.StartRecording()
	defer rec.Stop()
	req := httptest.NewRequest(http.MethodGet, "/core/v1/7/object", nil)
	req.Header.Set("X-Request-ID", "0123456789abcdef")
	testRouter().ServeHTTP(httptest.NewRecorder(), req)
	if evs := rec.Named("http.request.end"); len(evs) != 1 || evs[0].RequestID != "0123456789abcdef" {
		t.Fatalf("events %+v, want the inbound request id", evs)
	}
}

func TestHealthIsNotEmitted(t *testing.T) {
	rec := monitor.StartRecording()
	defer rec.Stop()
	testRouter().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
	if n := len(rec.Events()); n != 0 {
		t.Fatalf("%d events for /health, want 0", n)
	}
}

func TestPanicIsRecovered(t *testing.T) {
	rec := monitor.StartRecording()
	defer rec.Stop()
	w := httptest.NewRecorder()
	testRouter().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/core/v1/7/boom", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", w.Code)
	}
	panics := rec.Named("panic.recovered")
	if len(panics) != 1 || panics[0].Level != monitor.LevelError {
		t.Fatalf("panic.recovered events %+v, want one at error", panics)
	}
	d := eventData(t, panics[0])
	if d["error"] != "nil map" || d["path"] != "/core/v1/{sessionId}/boom" || d["stacktrace"] == "" {
		t.Fatalf("panic data %+v", d)
	}
	ends := rec.Named("http.request.end")
	if len(ends) != 1 || ends[0].Level != monitor.LevelError || eventData(t, ends[0])["status_code"] != 500 {
		t.Fatalf("http.request.end %+v, want one 500 at error", ends)
	}
}
