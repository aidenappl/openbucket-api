package middleware

import (
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	monitor "github.com/aidenappl/go-monitor"
	"github.com/aidenappl/openbucket-api/timing"
	"github.com/gorilla/mux"
)

// statusResponseWriter captures the status code and adds the Server-Timing
// header just before the headers go out. It also carries what the request's
// http.request.end event needs that only inner layers know: the response size,
// the authenticated user (SetUser) and why it failed (RecordFailure).
type statusResponseWriter struct {
	http.ResponseWriter
	rec         *timing.Recorder
	status      int
	wroteHeader bool
	bytes       int
	userID      string
	failure     *failure
}

// failure is why a request failed, as reported by responder.SendError.
type failure struct {
	message string
	err     string
}

func (w *statusResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	w.Header().Set("Server-Timing", w.rec.Header())
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusResponseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// RecordFailure keeps the reason a request failed so it lands on the request's
// Monitor event. responder.SendError calls it through the writer chain.
func (w *statusResponseWriter) RecordFailure(message string, err error) {
	f := &failure{message: message}
	if err != nil {
		f.err = err.Error()
	}
	w.failure = f
}

// findStatusWriter locates this package's writer under any wrappers (gzip).
func findStatusWriter(w http.ResponseWriter) *statusResponseWriter {
	for w != nil {
		if sw, ok := w.(*statusResponseWriter); ok {
			return sw
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

// SetUser attributes the request to an authenticated user on its Monitor
// event. Call it only once authentication has succeeded.
func SetUser(w http.ResponseWriter, userID int) {
	if sw := findStatusWriter(w); sw != nil {
		sw.userID = strconv.Itoa(userID)
	}
}

// LoggingMiddleware logs method, URI, status and duration, gives every request
// a timing.Recorder whose spans (auth, storage, total) are sent as
// Server-Timing, and emits one http.request.end event to Monitor per request
// (5xx error, 4xx warn, else info). The request gets a request_id and trace_id
// (the caller's when valid, else fresh), echoed as X-Request-ID / X-Trace-ID,
// so every event emitted while serving it carries them.
//
// "/" and "/health" are neither logged nor emitted: they are liveness polls.
func LoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, rec := timing.WithRecorder(r.Context())
		quiet := r.URL.Path == "/" || r.URL.Path == "/health"
		if !quiet {
			requestID := validCorrelationID(r.Header.Get("X-Request-ID"))
			if requestID == "" {
				requestID = monitor.NewRequestID()
			}
			traceID := validCorrelationID(traceIDFrom(r))
			if traceID == "" {
				traceID = monitor.NewTraceID()
			}
			ctx = monitor.WithTraceID(monitor.WithRequestID(ctx, requestID), traceID)
			w.Header().Set("X-Request-ID", requestID)
			w.Header().Set("X-Trace-ID", traceID)
		}
		sw := &statusResponseWriter{ResponseWriter: w, rec: rec}
		r = r.WithContext(ctx)
		next.ServeHTTP(sw, r)
		if quiet {
			return
		}
		if !sw.wroteHeader {
			sw.status = http.StatusOK
		}
		elapsed := rec.Elapsed()
		log.Printf("%s %s %d %s", r.Method, r.RequestURI, sw.status, elapsed.Round(100*time.Microsecond))
		emitRequest(r, sw, elapsed)
	})
}

// emitRequest sends the request's one Monitor event. The path is the route
// template, never the raw URI: query strings carry object keys and presign
// parameters, and a template groups one failing endpoint into one issue.
func emitRequest(r *http.Request, sw *statusResponseWriter, elapsed time.Duration) {
	route := RouteTemplate(r)
	data := map[string]any{
		"method":         r.Method,
		"path":           route,
		"status_code":    sw.status,
		"duration_ms":    elapsed.Milliseconds(),
		"response_bytes": sw.bytes,
		"client_ip":      clientIP(r),
		"user_agent":     r.UserAgent(),
	}
	if route != UnmatchedRoute {
		data["request_path"] = r.URL.Path
	}
	if f := sw.failure; f != nil {
		data["error_message"] = f.message
		if f.err != "" {
			data["error"] = f.err
		}
	}

	level := monitor.LevelInfo
	switch {
	case sw.status >= 500:
		level = monitor.LevelError
	case sw.status == http.StatusNotFound && route == UnmatchedRoute:
		// A path this API doesn't have is a crawler or scanner, not a client
		// bug: counted at info, never a warning.
	case sw.status >= 400:
		level = monitor.LevelWarn
	}

	ctx := r.Context()
	if sw.userID != "" {
		ctx = monitor.WithUserID(ctx, sw.userID)
	}
	monitor.Emit(ctx, "http.request.end", data, monitor.WithLevel(level))
}

// UnmatchedRoute is the route template of a request no route matched. It is a
// constant on purpose: an unmatched path is caller-controlled, so it never
// becomes a grouping key.
const UnmatchedRoute = "(unmatched)"

// RouteTemplate is the matched route pattern ("/core/v1/{sessionId}/object").
func RouteTemplate(r *http.Request) string {
	if route := mux.CurrentRoute(r); route != nil {
		if t, err := route.GetPathTemplate(); err == nil {
			return t
		}
	}
	return UnmatchedRoute
}

// Wrap applies mws to h in the order router.Use would (mws[0] outermost), for
// handlers r.Use never reaches: the router's NotFound and MethodNotAllowed
// handlers. Without it an unmatched request produces no event at all.
func Wrap(h http.Handler, mws ...mux.MiddlewareFunc) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// MethodNotAllowed answers 405 with an empty body, as mux does by default.
func MethodNotAllowed() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
}

// clientIP is the left-most X-Forwarded-For entry, then X-Real-IP, then the
// peer address. Client-controlled: it identifies a caller for diagnosis and
// authorizes nothing.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := net.ParseIP(strings.TrimSpace(first)); ip != nil {
			return ip.String()
		}
	}
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ip != nil {
		return ip.String()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// ExposeTiming lets the listed origins read Server-Timing and resource timing
// from scripts (performance.getEntries), which cross-origin needs
// Timing-Allow-Origin for.
func ExposeTiming(origins []string) func(http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if o := r.Header.Get("Origin"); allowed[o] {
				w.Header().Set("Timing-Allow-Origin", o)
			}
			next.ServeHTTP(w, r)
		})
	}
}
