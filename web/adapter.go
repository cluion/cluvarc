package web

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"runtime/debug"
	"strings"

	"github.com/cluion/cluvarc/logging"
	"github.com/cluion/cluvarc/validation"
)

// Problem is an error response before it is written: its status, a detail that is safe to show, and any field errors.
type Problem struct {
	Status int
	Detail string
	Errors validation.Errors
}

// ErrorRenderer writes an error response; RenderErrors makes the router use one.
type ErrorRenderer func(w http.ResponseWriter, r *http.Request, p Problem) error

// RenderErrors makes the router write every error response with render: errors from handlers and middleware, panics, paths and methods no route matches, and rejected cross-origin requests.
// r is the request as the middleware passed it on, so it carries what middleware added, such as the signed-in user; for a request no route takes, that is the middleware added to the router itself.
// render can fall back to WriteProblem, such as for API paths; if it fails or writes nothing, the router sends the problem response itself.
func RenderErrors(render ErrorRenderer) RouterOption {
	return func(t *table) {
		if render == nil {
			t.errs = append(t.errs, errors.New("web: RenderErrors: nil renderer"))
			return
		}
		t.render = render
	}
}

// problemBody is an RFC 9457 problem details response body.
type problemBody struct {
	Title  string            `json:"title"`
	Status int               `json:"status"`
	Detail string            `json:"detail,omitempty"`
	Errors validation.Errors `json:"errors,omitempty"`
}

// WriteProblem writes p as an RFC 9457 application/problem+json response, the router's default error response.
func WriteProblem(w http.ResponseWriter, _ *http.Request, p Problem) error {
	// Allow invalid UTF-8 so a detail built from client input can always be sent.
	b, err := json.Marshal(problemBody{Title: http.StatusText(p.Status), Status: p.Status, Detail: p.Detail, Errors: p.Errors}, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		w.WriteHeader(p.Status)
		return err
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_, err = w.Write(b)
	return err
}

// writeError writes p, with the headers of the error it came from, using the router's renderer, if any, or as a problem response.
func (t *table) writeError(w http.ResponseWriter, r *http.Request, p Problem, header http.Header) {
	// Headers that describe the content the handler meant to send, or its caching, must not apply to the error.
	for _, k := range [...]string{"Cache-Control", "ETag", "Last-Modified", "Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition"} {
		w.Header().Del(k)
	}
	for k, vs := range header {
		w.Header().Del(k)
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	if t.render != nil {
		sw := &startWatch{ResponseWriter: w}
		err := t.render(sw, r, p)
		if err != nil {
			t.log.ErrorContext(r.Context(), "web: error renderer failed", "status", p.Status, "error", err)
		}
		if sw.started {
			return
		}
	}
	if err := WriteProblem(w, r, p); err != nil {
		t.log.DebugContext(r.Context(), "web: write error response", "error", err)
	}
}

// startWatch records whether an error renderer started the response.
type startWatch struct {
	http.ResponseWriter
	started bool
}

func (w *startWatch) WriteHeader(code int) {
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *startWatch) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

func (w *startWatch) FlushError() error {
	w.started = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController access to the underlying writer.
func (w *startWatch) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// classify maps an error to a problem with a client-safe detail, and the headers of an *Error; unknown errors become 500 with no detail.
func classify(err error) (Problem, http.Header) {
	var fields validation.Errors
	if errors.As(err, &fields) {
		return Problem{Status: http.StatusUnprocessableEntity, Errors: fields}, nil
	}
	var he *Error
	if errors.As(err, &he) && he.Status >= 400 && he.Status <= 599 {
		return Problem{Status: he.Status, Detail: he.Detail}, he.Header
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return Problem{Status: http.StatusRequestEntityTooLarge, Detail: "request body is too large"}, nil
	}
	if errors.As(err, new(readError)) {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return Problem{Status: http.StatusRequestTimeout, Detail: "the request body was not sent in time"}, nil
		}
		return Problem{Status: http.StatusBadRequest, Detail: "the request body could not be read"}, nil
	}
	// Only reading the request's form returns these, such as r.FormFile.
	if errors.Is(err, http.ErrNotMultipart) {
		return Problem{Status: http.StatusUnsupportedMediaType, Detail: "request body must be a multipart form"}, nil
	}
	if errors.Is(err, http.ErrMissingFile) {
		return Problem{Status: http.StatusBadRequest, Detail: "the form is missing a file"}, nil
	}
	return Problem{Status: http.StatusInternalServerError}, nil
}

// rootHandler wraps every response so routes and the mux's own 404 and 405 replies share the error format.
// Those replies, and rejected cross-origin requests, pass the root router's middleware, as routes do.
// It also adds the security headers and any CORS headers, answers CORS preflight requests, rejects cross-origin browser requests that change state, and gives each request an ID, sent as X-Request-Id, added to log records written with the request's context and returned by RequestID.
// Behind a trusted proxy, it sets RemoteAddr to the client's address.
type rootHandler struct {
	mux *http.ServeMux
	t   *table
}

func (h rootHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	id := h.t.requestID(r)
	w.Header().Set("X-Request-Id", id)
	r = r.WithContext(context.WithValue(logging.With(r.Context(), slog.String("request_id", id)), requestIDKey{}, id))
	if len(h.t.proxies) > 0 {
		r.RemoteAddr = h.t.clientAddr(r) // r is WithContext's copy, so the server's request keeps the proxy's address
	}
	if h.t.cors != nil && h.t.cors.serve(w, r) {
		return
	}
	if err := h.t.csrf.Check(r); err != nil {
		h.t.rejects[http.StatusForbidden].ServeHTTP(w, r)
		return
	}
	h.mux.ServeHTTP(&responseWriter{ResponseWriter: w, t: h.t, req: r}, r)
}

type requestIDKey struct{}

// RequestID returns the ID of the request that ctx belongs to, as sent in its X-Request-Id response header, or "" for a context from elsewhere.
// Show it on an error page, or pass it to work the request starts, so a report can be matched to the log records.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// requestID returns the X-Request-Id of a request from a trusted proxy when ProxyRequestID is set and the ID is valid, or else a new ID.
func (t *table) requestID(r *http.Request) string {
	if !t.proxyID {
		return newRequestID()
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	ids := r.Header.Values("X-Request-Id")
	if err != nil || !t.trusted(ap.Addr()) || len(ids) == 0 {
		return newRequestID()
	}
	// A proxy that adds its header after the client's puts it last.
	id := ids[len(ids)-1]
	if id == "" || len(id) > 128 || strings.ContainsFunc(id, func(c rune) bool { return c < '!' || c > '~' }) {
		return newRequestID()
	}
	return id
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
	t       *table
	req     *http.Request
	started bool
	matched bool
	muted   bool
}

func (w *responseWriter) WriteHeader(code int) {
	if !w.started && !w.matched && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
		w.started, w.muted = true, true
		w.t.rejects[code].ServeHTTP(w.ResponseWriter, w.req)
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

// readError is an error from reading the request body, such as a timeout or a client that sent less than it announced; the client caused it.
type readError struct{ err error }

func (e readError) Error() string { return e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// markedBody marks the errors of reading the request body as readError, except its end and the body limit.
type markedBody struct{ io.ReadCloser }

func (b markedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !errors.As(err, new(*http.MaxBytesError)) {
		err = readError{err}
	}
	return n, err
}

// endpoint adapts a route's handler chain to http.Handler and turns errors and panics into error responses.
type endpoint struct {
	h       Handler
	t       *table
	maxBody int64
}

// reached holds the request as the route's own handler received it, so an error renderer sees what middleware added.
type reached struct{ r *http.Request }

type reachedKey struct{}

// or returns the request the handler received, or r when there is no record.
func (rc *reached) or(r *http.Request) *http.Request {
	if rc == nil {
		return r
	}
	return rc.r
}

// recordReached wraps a route's handler, inside its middleware, to fill the endpoint's reached.
func recordReached(h Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if rc, ok := r.Context().Value(reachedKey{}).(*reached); ok {
			rc.r = r
		}
		return h(w, r)
	}
}

func (e endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rw, ok := w.(*responseWriter)
	if !ok {
		rw = &responseWriter{ResponseWriter: w, t: e.t, req: r}
	}
	rw.matched = true
	// The body limit applies before the middleware, which may read the body too.
	limited := *r
	limited.Body = markedBody{http.MaxBytesReader(w, r.Body, e.maxBody)}
	r = &limited
	var rc *reached
	if e.t.render != nil {
		// Only a renderer needs it, so routers without one pay nothing per request.
		rc = &reached{r: r}
		r = r.WithContext(context.WithValue(r.Context(), reachedKey{}, rc))
	}
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if p == http.ErrAbortHandler {
			panic(p)
		}
		e.t.log.ErrorContext(r.Context(), "web: handler panicked", "method", r.Method, "pattern", r.Pattern, "panic", p, "stack", string(debug.Stack()))
		if !rw.started {
			e.t.writeError(rw, rc.or(r), Problem{Status: http.StatusInternalServerError}, nil)
		}
	}()
	if err := e.h(rw, r); err != nil {
		e.fail(rw, rc.or(r), err)
	}
}

func (e endpoint) fail(w *responseWriter, r *http.Request, err error) {
	log := e.t.log
	if w.started {
		level := slog.LevelError
		if r.Context().Err() != nil {
			// The client went away, as it does when it stops a download or a stream; that is no failure of the app.
			level = slog.LevelDebug
		}
		log.Log(r.Context(), level, "web: error after the response started; closing the connection", "method", r.Method, "pattern", r.Pattern, "path", r.URL.Path, "error", err)
		// The status, and maybe part of the body, are gone already; cutting the connection keeps a truncated response from looking complete.
		panic(http.ErrAbortHandler)
	}
	p, header := classify(err)
	if p.Status >= http.StatusInternalServerError {
		log.ErrorContext(r.Context(), "web: request failed", "method", r.Method, "pattern", r.Pattern, "path", r.URL.Path, "error", err)
	} else {
		log.DebugContext(r.Context(), "web: request rejected", "method", r.Method, "pattern", r.Pattern, "path", r.URL.Path, "status", p.Status, "error", err)
	}
	e.t.writeError(w, r, p, header)
}
