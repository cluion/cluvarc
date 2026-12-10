package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cluion/cluvarc/web"
)

func TestRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newRouter()
		r.Use(web.RateLimit(3, time.Minute, web.ClientIP))
		r.Get("/", func(w http.ResponseWriter, _ *http.Request) error {
			w.WriteHeader(http.StatusNoContent)
			return nil
		})
		h := mustHandler(t, r)
		from := func(addr string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = addr
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec
		}

		for i := range 3 {
			if rec := from("192.0.2.1:1000"); rec.Code != http.StatusNoContent {
				t.Fatalf("request %d = %d", i+1, rec.Code)
			}
		}
		// Another connection from the same client counts against the same limit.
		rec := from("192.0.2.1:2000")
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "20" {
			t.Fatalf("over the limit = %d with Retry-After %q, want 429 after 20s", rec.Code, rec.Header().Get("Retry-After"))
		}
		if p := decodeProblem(t, rec); p.Detail != "too many requests, try again later" {
			t.Fatalf("detail = %q", p.Detail)
		}
		if rec := from("192.0.2.2:1000"); rec.Code != http.StatusNoContent {
			t.Fatalf("another client = %d, want its own limit", rec.Code)
		}

		// One request is earned back every period/n.
		time.Sleep(20 * time.Second)
		if rec := from("192.0.2.1:1000"); rec.Code != http.StatusNoContent {
			t.Fatalf("after waiting = %d", rec.Code)
		}
		if rec := from("192.0.2.1:1000"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("second request after waiting = %d, want 429", rec.Code)
		}
	})
}

func TestRateLimitRejectsBadArguments(t *testing.T) {
	for _, tt := range []struct {
		n      int
		period time.Duration
		key    func(*http.Request) string
	}{
		{0, time.Minute, web.ClientIP},
		{1, 0, web.ClientIP},
		{1, time.Minute, nil},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("RateLimit(%d, %s, key set %t) should panic", tt.n, tt.period, tt.key != nil)
				}
			}()
			web.RateLimit(tt.n, tt.period, tt.key)
		}()
	}
}

func TestClientIP(t *testing.T) {
	for addr, want := range map[string]string{
		"192.0.2.1:1234":             "192.0.2.1",
		"[::ffff:192.0.2.1]:1234":    "192.0.2.1",
		"[2001:db8:1:2:3:4:5:6]:443": "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff::1]:443": "2001:db8:1:2::/64",
		"[fe80::1%eth0]:80":          "fe80::/64",
		"not an address":             "not an address",
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = addr
		if got := web.ClientIP(req); got != want {
			t.Errorf("ClientIP(%q) = %q, want %q", addr, got, want)
		}
	}
}
