// Package scenario defines the requests every framework in the comparison answers the same way, and how they are measured.
//
// GET /api/users/{id} parses the id as an int64, answers 400 when it is not one, and returns a user as JSON.
// POST /api/users decodes a JSON body, requires a name and a valid email address, and returns the user as JSON with 201.
//
// The database scenario does the same under /api/db/users with a real table:
// GET reads the row by primary key and answers 404 when there is none, and POST inserts a row and returns it with its new id.
package scenario

import (
	"bytes"
	"cmp"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// User is the response body of both requests.
type User struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// The targets of the two requests.
const (
	ShowPath   = "/api/users/7"
	CreatePath = "/api/users"
)

// The targets of the database scenario, which reads and inserts rows of Table in the PostgreSQL database at DATABASE_URL.
const (
	DBShowPath   = "/api/db/users/7"
	DBCreatePath = "/api/db/users"
)

// Table is the table of the database scenario: bench_users (id bigserial primary key, name text not null, email text not null).
const Table = "bench_users"

// Payload is the body of the create request.
var Payload = []byte(`{"name":"Ada","email":"ada@example.com"}`)

// Serve runs the handler on the address in ADDR, 127.0.0.1:8080 by default, until the process is stopped.
func Serve(handler func() (http.Handler, error)) {
	h, err := handler()
	if err != nil {
		log.Fatal(err)
	}
	addr := cmp.Or(os.Getenv("ADDR"), "127.0.0.1:8080")
	log.Fatal(http.ListenAndServe(addr, h))
}

// Bench measures both requests sent straight to the handler, so the numbers show framework overhead without network cost.
func Bench(b *testing.B, handler func() (http.Handler, error)) {
	h, err := handler()
	if err != nil {
		b.Fatal(err)
	}
	b.Run("Show", func(b *testing.B) { run(b, h, http.MethodGet, ShowPath, nil, http.StatusOK) })
	b.Run("Create", func(b *testing.B) { run(b, h, http.MethodPost, CreatePath, Payload, http.StatusCreated) })
}

// discardWriter is a reusable ResponseWriter, so the writer itself adds no allocations.
type discardWriter struct {
	header http.Header
	code   int
}

func (w *discardWriter) Header() http.Header         { return w.header }
func (w *discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *discardWriter) WriteHeader(code int)        { w.code = code }

func run(b *testing.B, h http.Handler, method, target string, body []byte, wantCode int) {
	// The host matches the load test's, which Laravel Go's trusted host check requires.
	req := httptest.NewRequest(method, "http://127.0.0.1:8080"+target, nil)
	req.ContentLength = int64(len(body))
	rd := bytes.NewReader(body)
	reqBody := io.NopCloser(rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := &discardWriter{header: make(http.Header)}
	serve := func() {
		clear(w.header)
		w.code = http.StatusOK
		rd.Reset(body)
		req.Body = reqBody
		h.ServeHTTP(w, req)
	}
	serve()
	if w.code != wantCode {
		b.Fatalf("status = %d, want %d", w.code, wantCode)
	}
	b.ReportAllocs()
	for b.Loop() {
		serve()
	}
}
