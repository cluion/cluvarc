// Package benchmarks measures Cluvarc against equivalent hand-written net/http code.
// Requests go straight to the handler, so the numbers show framework overhead without network cost.
package benchmarks

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strconv"
	"testing"

	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

type user struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type showUser struct {
	ID int64 `path:"id"`
}

type createUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in createUser) Validate() error {
	return validation.Check(
		validation.Field("name", in.Name, validation.Required),
		validation.Field("email", in.Email, validation.Required, validation.Email),
	)
}

var payload = []byte(`{"name":"Ada","email":"ada@example.com"}`)

// discardWriter is a reusable ResponseWriter, so the writer itself adds no allocations.
type discardWriter struct {
	header http.Header
	code   int
}

func (w *discardWriter) Header() http.Header         { return w.header }
func (w *discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *discardWriter) WriteHeader(code int)        { w.code = code }

func run(b *testing.B, h http.Handler, method, target string, body []byte, wantCode int) {
	req := httptest.NewRequest(method, target, nil)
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

func cluvarcRouter(b *testing.B, register func(r *web.Router)) http.Handler {
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	register(r)
	h, err := r.Handler()
	if err != nil {
		b.Fatal(err)
	}
	return h
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	out, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

func BenchmarkShowNetHTTP(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, user{ID: id, Name: "Ada", Email: "ada@example.com"})
	})
	run(b, mux, http.MethodGet, "/users/7", nil, http.StatusOK)
}

func BenchmarkShowCluvarcNative(b *testing.B) {
	h := cluvarcRouter(b, func(r *web.Router) {
		r.Get("/users/{id}", func(w http.ResponseWriter, r *http.Request) error {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				return web.NewError(http.StatusBadRequest, "invalid id")
			}
			return web.JSON(w, http.StatusOK, user{ID: id, Name: "Ada", Email: "ada@example.com"})
		})
	})
	run(b, h, http.MethodGet, "/users/7", nil, http.StatusOK)
}

func BenchmarkShowCluvarcTyped(b *testing.B) {
	h := cluvarcRouter(b, func(r *web.Router) {
		web.Get(r, "/users/{id}", func(_ context.Context, in showUser) (user, error) {
			return user{ID: in.ID, Name: "Ada", Email: "ada@example.com"}, nil
		})
	})
	run(b, h, http.MethodGet, "/users/7", nil, http.StatusOK)
}

// BenchmarkCreateNetHTTP does by hand what a typed handler does: content type check, size limit, strict decoding and validation.
func BenchmarkCreateNetHTTP(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var in createUser
		body := http.MaxBytesReader(w, r.Body, web.DefaultBodyLimit)
		if err := json.UnmarshalRead(body, &in, json.RejectUnknownMembers(true)); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if in.Name == "" || in.Email == "" {
			http.Error(w, "invalid", http.StatusUnprocessableEntity)
			return
		}
		if addr, err := mail.ParseAddress(in.Email); err != nil || addr.Address != in.Email {
			http.Error(w, "invalid", http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, http.StatusCreated, user{ID: 1, Name: in.Name, Email: in.Email})
	})
	run(b, mux, http.MethodPost, "/users", payload, http.StatusCreated)
}

func BenchmarkCreateCluvarcTyped(b *testing.B) {
	h := cluvarcRouter(b, func(r *web.Router) {
		web.Post(r, "/users", func(_ context.Context, in createUser) (user, error) {
			return user{ID: 1, Name: in.Name, Email: in.Email}, nil
		}, web.Status(http.StatusCreated))
	})
	run(b, h, http.MethodPost, "/users", payload, http.StatusCreated)
}
