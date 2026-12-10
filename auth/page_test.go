package auth_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/web"
)

// flashApp saves notes with a flash message and shows it on the next page; no session cookie is sent, so the database stays empty.
func flashApp(t *testing.T, opts ...auth.SessionOption) http.Handler {
	sessions := auth.NewSessions(dbtest.Open(t, database.SQLite), opts...)
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	r.Use(sessions.Middleware)
	r.Post("/notes", func(w http.ResponseWriter, r *http.Request) error {
		if err := sessions.SetFlash(r.Context(), r.URL.Query().Get("msg")); err != nil {
			return err
		}
		if r.URL.Query().Has("fail") {
			return web.NewError(http.StatusUnprocessableEntity, "invalid note")
		}
		if r.URL.Query().Has("rerender") {
			// Stands in for a form shown again with its errors.
			w.WriteHeader(http.StatusUnprocessableEntity)
			return nil
		}
		http.Redirect(w, r, "/notes", http.StatusSeeOther)
		return nil
	})
	r.Get("/notes", func(w http.ResponseWriter, r *http.Request) error {
		msg, err := sessions.TakeFlash(r.Context())
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, msg)
		return err
	})
	r.Get("/logo", func(http.ResponseWriter, *http.Request) error { return nil })
	return mustHandler(t, r)
}

func mustHandler(t *testing.T, r *web.Router) http.Handler {
	t.Helper()
	h, err := r.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func send(h http.Handler, method, target string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// flashCookie returns the response's flash cookie, or nil.
func flashCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, line := range rec.Header().Values("Set-Cookie") {
		c, err := http.ParseSetCookie(line)
		if err != nil {
			t.Fatal(err)
		}
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestFlash(t *testing.T) {
	h := flashApp(t)
	const msg = "已儲存 \"Note\" <saved>; ok"
	rec := send(h, http.MethodPost, "/notes?msg="+url.QueryEscape(msg), nil)
	c := flashCookie(t, rec, "__Host-flash")
	if rec.Code != http.StatusSeeOther || c == nil || c.MaxAge != 60 || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("POST: status = %d, cookie = %+v; want 303 with a secure flash cookie for 60 seconds", rec.Code, c)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	// A request that does not read the message leaves it for the page.
	if rec := send(h, http.MethodGet, "/logo", c); flashCookie(t, rec, "__Host-flash") != nil {
		t.Fatalf("a request without TakeFlash changed the cookie: %q", rec.Header().Values("Set-Cookie"))
	}
	rec = send(h, http.MethodGet, "/notes", c)
	if gone := flashCookie(t, rec, "__Host-flash"); rec.Body.String() != msg || gone == nil || gone.MaxAge >= 0 {
		t.Fatalf("GET: body = %q, cookie = %+v; want the message and the cookie removed", rec.Body, gone)
	}
	if rec := send(h, http.MethodGet, "/notes", nil); rec.Body.String() != "" || len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("GET without a flash: body = %q, Set-Cookie = %q", rec.Body, rec.Header().Values("Set-Cookie"))
	}
	// A failed request sends no message, and a value the server did not write reads as none but is removed.
	for _, target := range []string{"/notes?fail&msg=saved", "/notes?rerender&msg=saved"} {
		if rec := send(h, http.MethodPost, target, nil); rec.Code != http.StatusUnprocessableEntity || flashCookie(t, rec, "__Host-flash") != nil {
			t.Fatalf("POST %s: status = %d, Set-Cookie = %q; want 422 without a flash", target, rec.Code, rec.Header().Values("Set-Cookie"))
		}
	}
	rec = send(h, http.MethodGet, "/notes", &http.Cookie{Name: "__Host-flash", Value: "!!"})
	if gone := flashCookie(t, rec, "__Host-flash"); rec.Body.String() != "" || gone == nil || gone.MaxAge >= 0 {
		t.Fatalf("GET with a bad flash: body = %q, cookie = %+v", rec.Body, gone)
	}
	for _, n := range []int{0, 1025} {
		if rec := send(h, http.MethodPost, "/notes?msg="+strings.Repeat("a", n), nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("message of %d bytes: status = %d, want 500", n, rec.Code)
		}
	}
	if rec := send(h, http.MethodPost, "/notes?msg="+strings.Repeat("a", 1024), nil); rec.Code != http.StatusSeeOther {
		t.Errorf("message of 1024 bytes: status = %d, want 303", rec.Code)
	}
}

func TestFlashWithInsecureCookie(t *testing.T) {
	h := flashApp(t, auth.InsecureCookie())
	rec := send(h, http.MethodPost, "/notes?msg=saved", nil)
	c := flashCookie(t, rec, "flash")
	if c == nil || c.Secure {
		t.Fatalf("cookie = %+v, want a flash cookie without Secure", c)
	}
	if rec := send(h, http.MethodGet, "/notes", c); rec.Body.String() != "saved" {
		t.Fatalf("GET: body = %q, want saved", rec.Body)
	}
}

func TestFlashNeedsTheMiddleware(t *testing.T) {
	sessions := auth.NewSessions(dbtest.Open(t, database.SQLite))
	if err := sessions.SetFlash(context.Background(), "saved"); err == nil {
		t.Error("SetFlash without the middleware should fail")
	}
	if _, err := sessions.TakeFlash(context.Background()); err == nil {
		t.Error("TakeFlash without the middleware should fail")
	}
}

func TestLoginRedirect(t *testing.T) {
	pages := func(loginPath string) http.Handler {
		r := web.NewRouter(slog.New(slog.DiscardHandler))
		r.Use(func(next web.Handler) web.Handler {
			return func(w http.ResponseWriter, r *http.Request) error {
				if id := r.Header.Get("X-User"); id != "" {
					r = r.WithContext(auth.WithUser(r.Context(), auth.User{ID: id}))
				}
				return next(w, r)
			}
		})
		r.Get("/login", func(w http.ResponseWriter, r *http.Request) error {
			_, err := io.WriteString(w, auth.ReturnTo(r, "/home"))
			return err
		})
		r.Group("/notes", func(r *web.Router) {
			r.Use(auth.LoginRedirect(loginPath))
			r.Get("/{id}", func(http.ResponseWriter, *http.Request) error { return nil })
			r.Post("", func(http.ResponseWriter, *http.Request) error { return nil })
		})
		return mustHandler(t, r)
	}
	h := pages("/login")
	for _, tt := range []struct{ method, target, want string }{
		{http.MethodGet, "/notes/5?tab=all", "/login?next=%2Fnotes%2F5%3Ftab%3Dall"},
		{http.MethodHead, "/notes/5", "/login?next=%2Fnotes%2F5"},
		{http.MethodPost, "/notes", "/login"},
	} {
		rec := send(h, tt.method, tt.target, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tt.want {
			t.Errorf("%s %s: status = %d, Location = %q; want 303 to %s", tt.method, tt.target, rec.Code, rec.Header().Get("Location"), tt.want)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/notes/5", nil)
	req.Header.Set("X-User", "7")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("signed in: status = %d, want 200", rec.Code)
	}
	// The sign-in page gets the page back from the redirect.
	if rec := send(h, http.MethodGet, send(h, http.MethodGet, "/notes/5?tab=all", nil).Header().Get("Location"), nil); rec.Body.String() != "/notes/5?tab=all" {
		t.Errorf("ReturnTo after the redirect = %q, want /notes/5?tab=all", rec.Body)
	}
	if loc := send(pages("/login?lang=en"), http.MethodGet, "/notes/5", nil).Header().Get("Location"); loc != "/login?lang=en&next=%2Fnotes%2F5" {
		t.Errorf("Location = %q, want the next parameter added to the query", loc)
	}
	for _, p := range []string{"", "login", "//evil.example/login", "https://evil.example/login"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("LoginRedirect(%q) should panic", p)
				}
			}()
			auth.LoginRedirect(p)
		}()
	}
}

func TestReturnToKeepsLocalPaths(t *testing.T) {
	for next, want := range map[string]string{
		"/notes/5?tab=all":        "/notes/5?tab=all",
		"/%2F%2Fevil.example":     "/%2F%2Fevil.example",
		"":                        "/home",
		"notes":                   "/home",
		"//evil.example":          "/home",
		"/\\evil.example":         "/home",
		"/\t/evil.example":        "/home",
		"https://evil.example/":   "/home",
		"javascript:alert(1)":     "/home",
		"/notes\r\nSet-Cookie: x": "/home",
	} {
		r := httptest.NewRequest(http.MethodGet, "/login?next="+url.QueryEscape(next), nil)
		if got := auth.ReturnTo(r, "/home"); got != want {
			t.Errorf("ReturnTo(next=%q) = %q, want %q", next, got, want)
		}
	}
}
