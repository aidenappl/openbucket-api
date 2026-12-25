package middleware

import (
	"fmt"
	"log"
	"net/http"
	"runtime/debug"

	monitor "github.com/aidenappl/go-monitor"
	"github.com/aidenappl/openbucket-api/responder"
)

// RecoverMiddleware turns a panicking handler into a 500 and a
// panic.recovered event (level error, with the stack) instead of a dropped
// connection that nothing records. Register it right after LoggingMiddleware,
// so the request's own http.request.end still fires with the 500.
func RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				// net/http's deliberate abort, not a bug.
				panic(rec)
			}
			stack := string(debug.Stack())
			log.Printf("panic: %s %s: %v\n%s", r.Method, RouteTemplate(r), rec, stack)
			monitor.Emit(r.Context(), "panic.recovered", map[string]any{
				"error":      fmt.Sprint(rec),
				"panic_type": fmt.Sprintf("%T", rec),
				"method":     r.Method,
				"path":       RouteTemplate(r),
				"stacktrace": stack,
			}, monitor.WithLevel(monitor.LevelError))

			// Answer only if the handler hadn't started its response; otherwise
			// the status is already out and the client sees a cut-off body.
			if sw := findStatusWriter(w); sw == nil || !sw.wroteHeader {
				responder.SendError(w, http.StatusInternalServerError, "internal server error", fmt.Errorf("panic: %v", rec))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
