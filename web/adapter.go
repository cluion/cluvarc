package web

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime/debug"

	"go.cluion.com/cluvarc/logging"
	"go.cluion.com/cluvarc/validation"
)

// problem is an RFC 9457 problem details response body.
type problem struct {
	Title  string            `json:"title"`
	Status int               `json:"status"`
	Detail string            `json:"detail,omitempty"`
	Errors validation.Errors `json:"errors,omitempty"`
}

// writeProblem writes an application/problem+json response.
func writeProblem(w http.ResponseWriter, status int, detail string, fields validation.Errors) error {
	// Allow invalid UTF-8 so a detail built from client input can always be sent.
	b, err := json.Marshal(problem{Title: http.StatusText(status), Status: status, Detail: detail, Errors: fields}, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		w.WriteHeader(status)
		return err
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, err = w.Write(b)
	return err
}

// classify maps an error to a status, a client-safe detail and field errors; unknown errors become 500 with no detail.
func classify(err error) (int, string, validation.Errors) {
	var fields validation.Errors
	if errors.As(err, &fields) {
		return http.StatusUnprocessableEntity, "", fields
	}
	var he *Error
	if errors.As(err, &he) && he.Status >= 400 && he.Status <= 599 {
		return he.Status, he.Detail, nil
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, "request body is too large", nil
	}
	return http.StatusInternalServerError, "", nil
}

// rootHandler wraps every response so routes and the mux's own 404 and 405 replies share the error format.
// It also adds the security headers, rejects cross-origin browser requests that change state, and gives each request an ID, sent as X-Request-Id and added to log records written with the request's context.
type rootHandler struct {
	mux  *http.ServeMux
	log  *slog.Logger
	csrf *http.CrossOriginProtection
}

func (h rootHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	// ponytail: an X-Request-Id from a proxy is not trusted; add an option to keep it when a deployment needs end-to-end IDs.
	id := newRequestID()
	w.Header().Set("X-Request-Id", id)
	r = r.WithContext(logging.With(r.Context(), slog.String("request_id", id)))
	if err := h.csrf.Check(r); err != nil {
		if err := writeProblem(w, http.StatusForbidden, "cross-origin request rejected", nil); err != nil {
			h.log.Debug("web: write error response", "error", err)
		}
		return
	}
	h.mux.ServeHTTP(&responseWriter{ResponseWriter: w, log: h.log}, r)
}

// newRequestID returns 32 hex digits from the runtime's ChaCha8 generator, which needs no system call per request.
// A request ID only ties log records together and is not a secret, so it does not need crypto/rand.
func newRequestID() string {
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:8], rand.Uint64())
	binary.LittleEndian.PutUint64(b[8:], rand.Uint64())
	var dst [32]byte
	hex.Encode(dst[:], b[:])
	return string(dst[:])
}

// responseWriter records whether the response has started, so an error is never written after content.
// Until a route matches, it replaces the mux's plain-text 404 and 405 replies with problem responses.
type responseWriter struct {
	http.ResponseWriter
	log     *slog.Logger
	started bool
	matched bool
	muted   bool
}

func (w *responseWriter) WriteHeader(code int) {
	if !w.started && !w.matched && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
		w.started, w.muted = true, true
		if err := writeProblem(w.ResponseWriter, code, "", nil); err != nil {
			w.log.Debug("web: write error response", "error", err)
		}
		return
	}
	// Informational 1xx headers, except 101, do not start the response.
	if code >= http.StatusOK || code == http.StatusSwitchingProtocols {
		w.started = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if w.muted {
		return len(b), nil
	}
	w.started = true
	return w.ResponseWriter.Write(b)
}

// ReadFrom keeps the underlying writer's io.ReaderFrom fast path, such as sendfile for static files.
func (w *responseWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.muted {
		return io.Copy(io.Discard, src)
	}
	w.started = true
	return io.Copy(w.ResponseWriter, src)
}

// FlushError lets http.ResponseController flush while keeping track that the response has started.
func (w *responseWriter) FlushError() error {
	w.started = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController access to the underlying writer.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// endpoint adapts a route's handler chain to http.Handler and turns errors and panics into problem responses.
type endpoint struct {
	h   Handler
	log *slog.Logger
}

func (e endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rw, ok := w.(*responseWriter)
	if !ok {
		rw = &responseWriter{ResponseWriter: w, log: e.log}
	}
	rw.matched = true
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if p == http.ErrAbortHandler {
			panic(p)
		}
		e.log.ErrorContext(r.Context(), "web: handler panicked", "method", r.Method, "pattern", r.Pattern, "panic", p, "stack", string(debug.Stack()))
		if !rw.started {
			e.write(rw, http.StatusInternalServerError, "", nil)
		}
	}()
	if err := e.h(rw, r); err != nil {
		e.fail(rw, r, err)
	}
}

func (e endpoint) fail(w *responseWriter, r *http.Request, err error) {
	if w.started {
		e.log.WarnContext(r.Context(), "web: error after the response started", "method", r.Method, "pattern", r.Pattern, "error", err)
		return
	}
	status, detail, fields := classify(err)
	if status >= http.StatusInternalServerError {
		e.log.ErrorContext(r.Context(), "web: request failed", "method", r.Method, "pattern", r.Pattern, "path", r.URL.Path, "error", err)
	}
	e.write(w, status, detail, fields)
}

func (e endpoint) write(w http.ResponseWriter, status int, detail string, fields validation.Errors) {
	if err := writeProblem(w, status, detail, fields); err != nil {
		e.log.Debug("web: write error response", "error", err)
	}
}
