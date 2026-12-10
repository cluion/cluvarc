package web_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/web"
)

func TestCORS(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.CORS(web.CORSPolicy{
		Origins:     []string{"https://app.example"},
		Credentials: true,
		Expose:      []string{"Retry-After", "X-Request-Id"},
		MaxAge:      10 * time.Minute,
	}))
	r.Post("/notes", func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusCreated)
		return nil
	})
	h := mustHandler(t, r)
	send := func(method, path, origin string, header map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	preflight := map[string]string{"Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type, authorization"}
	tests := []struct {
		name, method, path, origin string
		header                     map[string]string
		status                     int
		want                       map[string]string
	}{
		{"preflight", http.MethodOptions, "/notes", "https://app.example", preflight, 204, map[string]string{
			"Access-Control-Allow-Origin":      "https://app.example",
			"Access-Control-Allow-Credentials": "true",
			"Access-Control-Allow-Methods":     "POST",
			"Access-Control-Allow-Headers":     "content-type, authorization",
			"Access-Control-Max-Age":           "600",
			"Access-Control-Expose-Headers":    "",
		}},
		{"preflight from another origin", http.MethodOptions, "/notes", "https://evil.example", preflight, 405, map[string]string{
			"Access-Control-Allow-Origin":  "",
			"Access-Control-Allow-Methods": "",
		}},
		{"request", http.MethodPost, "/notes", "https://app.example", nil, 201, map[string]string{
			"Access-Control-Allow-Origin":      "https://app.example",
			"Access-Control-Allow-Credentials": "true",
			"Access-Control-Expose-Headers":    "Retry-After, X-Request-Id",
			"Access-Control-Allow-Methods":     "",
		}},
		// A script reads error responses too, such as a 404's problem details.
		{"error response", http.MethodGet, "/missing", "https://app.example", nil, 404, map[string]string{
			"Access-Control-Allow-Origin": "https://app.example",
		}},
		{"request from another origin", http.MethodPost, "/notes", "https://evil.example", nil, 403, map[string]string{
			"Access-Control-Allow-Origin": "",
		}},
		// An OPTIONS request that is not a preflight goes to the routes.
		{"plain OPTIONS", http.MethodOptions, "/notes", "https://app.example", nil, 405, map[string]string{
			"Access-Control-Allow-Origin": "https://app.example",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := send(tt.method, tt.path, tt.origin, tt.header)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			for k, v := range tt.want {
				if got := rec.Header().Get(k); got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
			if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Origin") {
				t.Errorf("Vary = %q, want Origin in it", rec.Header().Values("Vary"))
			}
		})
	}
}

func TestCORSErrors(t *testing.T) {
	tests := []struct {
		name string
		opts []web.RouterOption
		want string
	}{
		{"no origins", []web.RouterOption{web.CORS(web.CORSPolicy{})}, "no origins"},
		{"wildcard", []web.RouterOption{web.CORS(web.CORSPolicy{Origins: []string{"*"}})}, `"*"`},
		{"upper case", []web.RouterOption{web.CORS(web.CORSPolicy{Origins: []string{"https://App.example"}})}, "lower case"},
		{"bad header", []web.RouterOption{web.CORS(web.CORSPolicy{Origins: []string{"https://app.example"}, Expose: []string{"X-A, X-B"}})}, "invalid header name"},
		{"negative max age", []web.RouterOption{web.CORS(web.CORSPolicy{Origins: []string{"https://app.example"}, MaxAge: -time.Second})}, "negative MaxAge"},
		{"twice", []web.RouterOption{web.CORS(web.CORSPolicy{Origins: []string{"https://a.example"}}), web.CORS(web.CORSPolicy{Origins: []string{"https://b.example"}})}, "more than once"},
	}
	for _, tt := range tests {
		_, err := web.NewRouter(slog.New(slog.DiscardHandler), tt.opts...).Handler()
		if err == nil || !strings.Contains(err.Error(), "web: CORS") || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: Handler error = %v, want web: CORS ... %s", tt.name, err, tt.want)
		}
	}
}
