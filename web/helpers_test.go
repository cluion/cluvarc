package web_test

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

// logBuffer collects log output and is safe for the server's goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newRouter() (*web.Router, *logBuffer) {
	logs := &logBuffer{}
	return web.NewRouter(slog.New(slog.NewTextHandler(logs, nil))), logs
}

func mustHandler(t testing.TB, r *web.Router) http.Handler {
	t.Helper()
	h, err := r.Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	return h
}

// request serves one request; a non-empty body is sent as application/json.
func request(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type problemBody struct {
	Title  string            `json:"title"`
	Status int               `json:"status"`
	Detail string            `json:"detail"`
	Errors validation.Errors `json:"errors"`
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) problemBody {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json; body %s", ct, rec.Body)
	}
	var p problemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem %s: %v", rec.Body, err)
	}
	if p.Status != rec.Code || p.Title != http.StatusText(rec.Code) {
		t.Fatalf("problem = %+v, want status and title for %d", p, rec.Code)
	}
	return p
}
