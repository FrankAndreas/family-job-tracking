// From the budget's backend-go, c6e67bc.

package api

import (
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
)

const serverFaultText = "Internal Server Error"

// faults answers every 500 as Starlette does: the plain text "Internal Server Error", whoever made it (a route's error,
// apierr.Write, Huma itself) and also after a panic. The frontend shows any "detail" it gets to the family, and a fault
// has none. What went wrong is logged where it happens (apierr, and here for a panic).
func faults(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &faultWriter{ResponseWriter: w}
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			slog.Error("A request panicked", "method", r.Method, "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
			if answer.written {
				// Half an answer is out: cut the connection, so it isn't taken for a whole one
				panic(http.ErrAbortHandler)
			}
			answer.WriteHeader(http.StatusInternalServerError)
		}()
		next.ServeHTTP(answer, r)
	})
}

// faultWriter puts Starlette's answer in the place of whatever a 500 would say.
type faultWriter struct {
	http.ResponseWriter
	written, fault bool
	// own: the handler's 500 is an answer of its own, with a detail for the user
	own bool
}

// keepAnswer lets the 500 that is written to w next stay as the handler writes it.
func keepAnswer(w http.ResponseWriter) {
	for {
		if f, ok := w.(*faultWriter); ok {
			f.own = true
			return
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = wrapped.Unwrap()
	}
}

func (f *faultWriter) WriteHeader(status int) {
	if f.written {
		return
	}
	// An informational status is not the answer yet
	f.written = status >= http.StatusOK
	if status != http.StatusInternalServerError || f.own {
		f.ResponseWriter.WriteHeader(status)
		return
	}
	f.fault = true
	// What the handler had set for its own answer
	f.Header().Del("Content-Length")
	f.Header().Del("Content-Disposition")
	f.Header().Set("Content-Type", "text/plain; charset=utf-8")
	f.ResponseWriter.WriteHeader(status)
	_, _ = io.WriteString(f.ResponseWriter, serverFaultText)
}

func (f *faultWriter) Write(b []byte) (int, error) {
	if !f.written {
		f.WriteHeader(http.StatusOK)
	}
	if f.fault {
		return len(b), nil
	}
	return f.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController.
func (f *faultWriter) Unwrap() http.ResponseWriter { return f.ResponseWriter }
