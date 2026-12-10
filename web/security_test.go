package web_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/web"
)

func TestSecurityHeaders(t *testing.T) {
	r, _ := newRouter()
	r.Get("/", text("ok"))
	r.Get("/embeddable", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		return nil
	})
	// The default values are shared between responses, so adding to one must not change the others.
	r.Get("/added", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Add("Referrer-Policy", "no-referrer")
		return nil
	})
	h := mustHandler(t, r)
	if got := request(h, http.MethodGet, "/added", "").Header().Values("Referrer-Policy"); len(got) != 2 {
		t.Errorf("Referrer-Policy after Add = %q, want two values", got)
	}
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	}
	for _, path := range []string{"/", "/missing"} {
		rec := request(h, http.MethodGet, path, "")
		for k, v := range want {
			if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
				t.Errorf("GET %s: %s = %q, want %q", path, k, got, v)
			}
		}
	}
	if got := request(h, http.MethodGet, "/embeddable", "").Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("a handler should be able to override a header, got %q", got)
	}
}

func TestCrossOriginRequestsThatChangeStateAreRejected(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		headers map[string]string
		trusted string
		want    int
	}{
		{"cross-site POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, "", 403},
		{"cross-site DELETE", http.MethodDelete, map[string]string{"Sec-Fetch-Site": "same-site"}, "", 403},
		{"foreign Origin without Sec-Fetch-Site", http.MethodPost, map[string]string{"Origin": "https://evil.example"}, "", 403},
		{"same-origin POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, "", 200},
		{"non-browser POST", http.MethodPost, nil, "", 200},
		{"cross-site GET", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}, "", 200},
		{"trusted origin", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://app.example"}, "https://app.example", 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts []web.RouterOption
			if tt.trusted != "" {
				opts = append(opts, web.TrustedOrigins(tt.trusted))
			}
			r := web.NewRouter(slog.New(slog.DiscardHandler), opts...)
			called := false
			r.Handle(tt.method, "/", func(http.ResponseWriter, *http.Request) error {
				called = true
				return nil
			})
			req := httptest.NewRequest(tt.method, "http://example.com/", nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			mustHandler(t, r).ServeHTTP(rec, req)
			if rec.Code != tt.want || called != (tt.want == 200) {
				t.Fatalf("status = %d, handler called = %v; want %d", rec.Code, called, tt.want)
			}
			if tt.want == 403 {
				if p := decodeProblem(t, rec); p.Detail != "cross-origin request rejected" {
					t.Fatalf("problem = %+v", p)
				}
			}
		})
	}
}

func TestBodyLimits(t *testing.T) {
	readAll := func(w http.ResponseWriter, r *http.Request) error {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}
	type in struct {
		Name string `json:"name"`
	}
	echo := func(_ context.Context, v in) (in, error) { return v, nil }
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.BodyLimit(20))
	r.Post("/native", readAll)
	web.Post(r, "/typed", echo)
	web.Post(r, "/typed-large", echo, web.RouteBodyLimit(100))
	h := mustHandler(t, r)
	small, large := `{"name":"ab"}`, `{"name":"`+strings.Repeat("a", 30)+`"}`
	tests := []struct {
		path, body string
		want       int
	}{
		{"/native", small, 200},
		{"/native", large, 413},
		{"/typed", small, 200},
		{"/typed", large, 413},
		{"/typed-large", large, 200},
	}
	for _, tt := range tests {
		rec := request(h, http.MethodPost, tt.path, tt.body)
		if rec.Code != tt.want {
			t.Errorf("POST %s with %d bytes = %d, want %d", tt.path, len(tt.body), rec.Code, tt.want)
		}
		if tt.want == 413 {
			if p := decodeProblem(t, rec); p.Detail == "" {
				t.Errorf("POST %s: problem should say the body is too large", tt.path)
			}
		}
	}
}

func TestGroupBodyLimit(t *testing.T) {
	readAll := func(_ http.ResponseWriter, r *http.Request) error {
		_, err := io.ReadAll(r.Body)
		return err
	}
	type in struct {
		Name string `json:"name"`
	}
	echo := func(_ context.Context, v in) (in, error) { return v, nil }
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.BodyLimit(20))
	r.Post("/small", readAll)
	r.Group("/uploads", func(r *web.Router) {
		r.BodyLimit(100)
		r.Post("/native", readAll)
		web.Post(r, "/typed", echo)
		web.Post(r, "/typed-own", echo, web.RouteBodyLimit(30))
		r.Group("/nested", func(r *web.Router) { r.Post("/native", readAll) })
	})
	r.Post("/after", readAll)
	h := mustHandler(t, r)
	large, huge := `{"name":"`+strings.Repeat("a", 30)+`"}`, `{"name":"`+strings.Repeat("a", 120)+`"}`
	tests := []struct {
		path, body string
		want       int
	}{
		{"/small", large, 413},
		{"/uploads/native", large, 200},
		{"/uploads/native", huge, 413},
		{"/uploads/typed", large, 200},
		{"/uploads/typed-own", large, 413},
		{"/uploads/nested/native", large, 200},
		{"/after", large, 413},
	}
	for _, tt := range tests {
		if rec := request(h, http.MethodPost, tt.path, tt.body); rec.Code != tt.want {
			t.Errorf("POST %s with %d bytes = %d, want %d", tt.path, len(tt.body), rec.Code, tt.want)
		}
	}

	r = web.NewRouter(slog.New(slog.DiscardHandler))
	r.Group("/late", func(r *web.Router) {
		r.Get("/", text("ok"))
		r.BodyLimit(10)
	})
	r.Group("/zero", func(r *web.Router) { r.BodyLimit(0) })
	_, err := r.Handler()
	for _, want := range []string{`BodyLimit in "/late" after routes were added`, `BodyLimit 0 in "/zero"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Handler error = %v, want it to mention %q", err, want)
		}
	}
}

func TestMiddlewareReadsWithinTheBodyLimit(t *testing.T) {
	// A middleware that reads the body, such as to check a signature, puts it back for the handler.
	var readErr error
	peek := func(next web.Handler) web.Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			b, err := io.ReadAll(r.Body)
			if readErr = err; err != nil {
				return err
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			return next(w, r)
		}
	}
	type in struct {
		Name string `json:"name"`
	}
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.BodyLimit(20))
	r.Use(peek)
	r.Post("/native", func(http.ResponseWriter, *http.Request) error { return nil })
	web.Post(r, "/typed", func(_ context.Context, v in) (in, error) { return v, nil }, web.RouteBodyLimit(100))
	h := mustHandler(t, r)
	large := `{"name":"` + strings.Repeat("a", 30) + `"}`
	tests := []struct {
		path    string
		want    int
		limited bool
	}{
		{"/native", 413, true},
		{"/typed", 200, false}, // the route's own limit, not the router's
		{"/missing", 413, true},
	}
	for _, tt := range tests {
		readErr = nil
		var tooLarge *http.MaxBytesError
		if rec := request(h, http.MethodPost, tt.path, large); rec.Code != tt.want || errors.As(readErr, &tooLarge) != tt.limited {
			t.Errorf("POST %s with %d bytes = %d, middleware read error %v; want %d, limited %v", tt.path, len(large), rec.Code, readErr, tt.want, tt.limited)
		}
	}
}

func TestRouterOptionErrors(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.BodyLimit(0), web.TrustedOrigins("not an origin"), nil,
		web.TrustedProxies("10.0.0.0/33"), web.TrustedProxies("proxy.example"))
	_, err := r.Handler()
	for _, want := range []string{"BodyLimit 0", "TrustedOrigins", "nil option", "10.0.0.0/33", "proxy.example"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Handler error = %v, want it to mention %q", err, want)
		}
	}
}

func TestTrustedOriginsThatNoBrowserSends(t *testing.T) {
	for origin, ok := range map[string]bool{
		"https://app.example.com":       true,
		"http://127.0.0.1:38423":        true,
		"https://app.example.com:8443":  true,
		"https://xn--bcher-kva.example": true,
		"HTTP://app.example.com":        false,
		"https://App.example.com":       false,
		"https://*.example.com":         false,
		"https://app.example.com:443":   false,
		"http://app.example.com:80":     false,
		"https://bücher.example":        false,
	} {
		_, err := web.NewRouter(slog.New(slog.DiscardHandler), web.TrustedOrigins(origin)).Handler()
		if ok != (err == nil) || err != nil && !strings.Contains(err.Error(), origin) {
			t.Errorf("TrustedOrigins(%q): Handler error = %v, want accepted = %v", origin, err, ok)
		}
	}
}

func TestTrustedProxiesSetTheClientAddress(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.TrustedProxies("10.0.0.0/8", "::1"))
	var got string
	r.Get("/", func(_ http.ResponseWriter, r *http.Request) error {
		got = r.RemoteAddr
		return nil
	})
	h := mustHandler(t, r)
	tests := []struct {
		name, remote string
		forwarded    []string
		want         string
	}{
		{"untrusted sender", "203.0.113.7:1234", []string{"198.51.100.1"}, "203.0.113.7:1234"},
		{"trusted proxy", "10.0.0.2:5678", []string{"198.51.100.1"}, "198.51.100.1:0"},
		{"value sent by the client", "10.0.0.2:5678", []string{"192.0.2.66, 198.51.100.1"}, "198.51.100.1:0"},
		{"chain of trusted proxies", "10.0.0.2:5678", []string{"198.51.100.1, 10.1.2.3"}, "198.51.100.1:0"},
		{"several header lines", "10.0.0.2:5678", []string{"192.0.2.66", "198.51.100.1, 10.1.2.3"}, "198.51.100.1:0"},
		{"only trusted addresses", "10.0.0.2:5678", []string{"10.9.9.9, 10.1.2.3"}, "10.9.9.9:0"},
		{"no header", "10.0.0.2:5678", nil, "10.0.0.2:5678"},
		{"not an address", "10.0.0.2:5678", []string{"198.51.100.1, unknown"}, "10.0.0.2:5678"},
		{"port", "10.0.0.2:5678", []string{"198.51.100.1:4711"}, "198.51.100.1:0"},
		{"IPv6", "[::1]:5678", []string{"2001:db8::1"}, "[2001:db8::1]:0"},
		{"IPv6 with port", "[::1]:5678", []string{"[2001:db8::1]:4711"}, "[2001:db8::1]:0"},
		{"IPv4-mapped", "[::ffff:10.0.0.2]:5678", []string{"::ffff:198.51.100.1"}, "198.51.100.1:0"},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tt.remote
		for _, v := range tt.forwarded {
			req.Header.Add("X-Forwarded-For", v)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got != tt.want || req.RemoteAddr != tt.remote {
			t.Errorf("%s: handler saw RemoteAddr %q, want %q; the server's request has %q", tt.name, got, tt.want, req.RemoteAddr)
		}
	}
}

func TestRateLimitCountsClientsBehindTrustedProxy(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.TrustedProxies("127.0.0.1"))
	r.Use(web.RateLimit(1, time.Hour, web.ClientIP))
	r.Get("/", text("ok"))
	h := mustHandler(t, r)
	for i, tt := range []struct {
		client string
		want   int
	}{{"198.51.100.1", 200}, {"198.51.100.2", 200}, {"198.51.100.1", 429}} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:5678"
		req.Header.Set("X-Forwarded-For", tt.client)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("request %d from %s through the proxy = %d, want %d", i+1, tt.client, rec.Code, tt.want)
		}
	}
}

// TestBodyReadErrorsAreClientErrors sends bodies that stop short, by stalling until the read timeout or by closing the connection's sending side.
func TestBodyReadErrorsAreClientErrors(t *testing.T) {
	type form struct {
		Name string `form:"name"`
	}
	type in struct {
		Name string `json:"name"`
	}
	r, logs := newRouter()
	r.Post("/native", func(_ http.ResponseWriter, r *http.Request) error {
		_, err := io.ReadAll(r.Body)
		return err
	})
	r.Post("/bind", func(_ http.ResponseWriter, r *http.Request) error {
		_, err := web.Bind[form](r)
		return err
	})
	web.Post(r, "/typed", func(_ context.Context, v in) (in, error) { return v, nil })
	srv := web.NewServer("127.0.0.1:0", mustHandler(t, r), slog.New(slog.DiscardHandler), web.ReadTimeout(200*time.Millisecond))
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		srv.Stop(context.Background())
	})

	send := func(path, contentType, part string, stall bool) int {
		conn, err := net.Dial("tcp", srv.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Type: %s\r\nContent-Length: 100\r\n\r\n%s", path, contentType, part)
		if !stall {
			conn.(*net.TCPConn).CloseWrite()
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, tt := range []struct{ path, contentType, part string }{
		{"/native", "application/octet-stream", "abc"},
		{"/bind", "application/x-www-form-urlencoded", "name=a"},
		{"/typed", "application/json", `{"name":`},
	} {
		if got := send(tt.path, tt.contentType, tt.part, true); got != http.StatusRequestTimeout {
			t.Errorf("POST %s that stalls = %d, want 408", tt.path, got)
		}
		if got := send(tt.path, tt.contentType, tt.part, false); got != http.StatusBadRequest {
			t.Errorf("POST %s that ends early = %d, want 400", tt.path, got)
		}
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("client errors were logged as errors:\n%s", logs)
	}
}

// TestServerReadTimeoutStopsSlowBodies sends headers promising a body that never arrives.
func TestServerReadTimeoutStopsSlowBodies(t *testing.T) {
	readErr := make(chan error, 1)
	r, _ := newRouter()
	r.Post("/upload", func(_ http.ResponseWriter, r *http.Request) error {
		_, err := io.ReadAll(r.Body)
		readErr <- err
		return err
	})
	srv := web.NewServer("127.0.0.1:0", mustHandler(t, r), slog.New(slog.DiscardHandler), web.ReadTimeout(100*time.Millisecond))
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		srv.Stop(context.Background())
	})

	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "POST /upload HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n")
	select {
	case err := <-readErr:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("reading the body failed with %v, want a deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler is still waiting for the body")
	}
}
