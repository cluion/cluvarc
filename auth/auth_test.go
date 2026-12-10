package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/web"
)

// app is a small app that signs users in and reports who is calling.
type app struct {
	h        http.Handler
	db       *database.DB
	sessions *auth.Sessions
	tokens   *auth.Tokens
}

func run(t *testing.T, fn func(t *testing.T, a app), opts ...auth.SessionOption) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		m, err := migration.New(db, auth.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		a := app{db: db, sessions: auth.NewSessions(db, opts...), tokens: auth.NewTokens(db)}
		r := web.NewRouter(slog.New(slog.DiscardHandler))
		r.Use(a.tokens.Middleware, a.sessions.Middleware)
		r.Post("/login", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.Login(r.Context(), r.URL.Query().Get("user"), r.URL.Query()["role"]...); err != nil {
				return err
			}
			if r.URL.Query().Has("remember") {
				if err := a.sessions.Remember(r.Context()); err != nil {
					return err
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		})
		r.Post("/logout", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.Logout(r.Context()); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		})
		r.Get("/public", func(w http.ResponseWriter, _ *http.Request) error { return nil })
		r.Get("/session-id", func(w http.ResponseWriter, r *http.Request) error {
			id, _ := auth.SessionID(r.Context())
			_, err := io.WriteString(w, id)
			return err
		})
		r.Post("/login-session-id", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.Login(r.Context(), "5"); err != nil {
				return err
			}
			id, _ := auth.SessionID(r.Context())
			_, err := io.WriteString(w, id)
			return err
		})
		r.Post("/revoke-others", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.RevokeOthers(r.Context()); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		})
		r.Post("/remember", func(w http.ResponseWriter, r *http.Request) error { return a.sessions.Remember(r.Context()) })
		r.Post("/login-stream", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.Login(r.Context(), "9"); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		})
		r.Post("/login-then-fail", func(w http.ResponseWriter, r *http.Request) error {
			if err := a.sessions.Login(r.Context(), "9"); err != nil {
				return err
			}
			if r.URL.Query().Has("hints") {
				w.WriteHeader(http.StatusEarlyHints)
			}
			// Stands in for an error page written by middleware inside Sessions.Middleware.
			http.Error(w, "something failed", http.StatusInternalServerError)
			return nil
		})
		r.Group("", func(r *web.Router) {
			r.Use(auth.SessionRequired)
			r.Get("/session-only", func(w http.ResponseWriter, _ *http.Request) error {
				w.WriteHeader(http.StatusNoContent)
				return nil
			})
		})
		r.Group("/admin", func(r *web.Router) {
			r.Use(auth.RequireRole("admin", "editor"))
			r.Get("", func(w http.ResponseWriter, _ *http.Request) error {
				w.WriteHeader(http.StatusNoContent)
				return nil
			})
		})
		r.Group("", func(r *web.Router) {
			r.Use(auth.Required)
			r.Get("/me", func(w http.ResponseWriter, r *http.Request) error {
				u, _ := auth.UserFrom(r.Context())
				return web.JSON(w, http.StatusOK, u)
			})
		})
		h, err := r.Handler()
		if err != nil {
			t.Fatal(err)
		}
		a.h = h
		fn(t, a)
	})
}

// call sends a request with an optional session cookie and Authorization header.
func (a app) call(method, target string, cookie *http.Cookie, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec
}

func (a app) login(t *testing.T, user string, cookie *http.Cookie) *http.Cookie {
	t.Helper()
	rec := a.call(http.MethodPost, "/login?user="+user, cookie, "")
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusNoContent || len(cookies) != 1 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("login = %d with cookies %v and Cache-Control %q", rec.Code, cookies, rec.Header().Get("Cache-Control"))
	}
	return cookies[0]
}

func (a app) whoAmI(cookie *http.Cookie, authorization string) (int, string) {
	rec := a.call(http.MethodGet, "/me", cookie, authorization)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func TestSessionLifecycle(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		rec := a.call(http.MethodGet, "/me", nil, "")
		if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("anonymous /me = %d, challenge %q; want 401 with a challenge", rec.Code, rec.Header().Get("WWW-Authenticate"))
		}

		first := a.login(t, "42", nil)
		if first.Name != "__Host-session" || !first.HttpOnly || !first.Secure || first.SameSite != http.SameSiteLaxMode ||
			first.Path != "/" || first.MaxAge != 0 || !first.Expires.IsZero() {
			t.Fatalf("cookie = %+v; want a secure, HttpOnly, SameSite=Lax browser-session cookie", first)
		}
		if code, body := a.whoAmI(first, ""); code != 200 || body != `{"ID":"42","TokenID":0,"Roles":[]}` {
			t.Fatalf("/me = %d %s", code, body)
		}
		var stored string
		if err := a.db.QueryRow("SELECT id FROM cluvarc_sessions").Scan(&stored); err != nil || stored == first.Value {
			t.Fatalf("stored id %q, %v; the table must hold a digest, not the cookie value", stored, err)
		}

		// Signing in again replaces the session, so the old cookie stops working.
		second := a.login(t, "43", first)
		if second.Value == first.Value {
			t.Fatal("login must issue a new session ID")
		}
		if code, _ := a.whoAmI(first, ""); code != 401 {
			t.Fatalf("the replaced cookie still works: %d", code)
		}
		if code, body := a.whoAmI(second, ""); code != 200 || !strings.Contains(body, `"43"`) {
			t.Fatalf("/me = %d %s", code, body)
		}

		rec = a.call(http.MethodPost, "/logout", second, "")
		cookies := rec.Result().Cookies()
		if rec.Code != 204 || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Fatalf("logout = %d with cookies %v; want the cookie removed", rec.Code, cookies)
		}
		if code, _ := a.whoAmI(second, ""); code != 401 {
			t.Fatalf("the cookie still works after logout: %d", code)
		}
	})
}

func TestLoginBeforeFlushKeepsTheCookie(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		rec := a.call(http.MethodPost, "/login-stream", nil, "")
		if !rec.Flushed || len(rec.Result().Cookies()) != 1 {
			t.Fatalf("flushed %v with cookies %v; want the session cookie", rec.Flushed, rec.Result().Cookies())
		}
	})
}

func TestFailedResponseAfterLoginSendsNoCookie(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		rec := a.call(http.MethodPost, "/login-then-fail", nil, "")
		if rec.Code != http.StatusInternalServerError || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("login then 500 = %d with cookies %v; want no session cookie", rec.Code, rec.Result().Cookies())
		}
		// A recorder keeps the first status, so a real server shows that 103 Early Hints does not decide on the cookie.
		srv := httptest.NewServer(a.h)
		defer srv.Close()
		resp, err := srv.Client().Post(srv.URL+"/login-then-fail?hints", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError || len(resp.Cookies()) != 0 {
			t.Fatalf("login, 103, then 500 = %d with cookies %v; want no session cookie", resp.StatusCode, resp.Cookies())
		}
	})
}

func TestInvalidSessionCookieIsIgnoredAndRemoved(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		forged := &http.Cookie{Name: "__Host-session", Value: "forged"}
		rec := a.call(http.MethodGet, "/public", forged, "")
		cookies := rec.Result().Cookies()
		if rec.Code != 200 || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Fatalf("GET /public = %d with cookies %v; want the forged cookie removed", rec.Code, cookies)
		}
		if code, _ := a.whoAmI(forged, ""); code != 401 {
			t.Fatalf("a forged cookie signed someone in: %d", code)
		}
	})
}

func TestSessionsExpire(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		idle := a.login(t, "1", nil)
		old := a.login(t, "2", nil)
		live := a.login(t, "3", nil)
		hour := time.Hour.Milliseconds()
		now := time.Now().UnixMilli()
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET last_seen_at = "+itoa(now-3*hour)+" WHERE user_id = '1'")
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET created_at = "+itoa(now-25*hour)+" WHERE user_id = '2'")
		for name, c := range map[string]*http.Cookie{"idle": idle, "too old": old} {
			if code, _ := a.whoAmI(c, ""); code != 401 {
				t.Errorf("%s session still works: %d", name, code)
			}
		}
		if code, _ := a.whoAmI(live, ""); code != 200 {
			t.Fatalf("live session = %d", code)
		}
		if err := a.sessions.Prune(t.Context()); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM cluvarc_sessions").Scan(&left); err != nil || left != 1 {
			t.Fatalf("sessions left after Prune = %d, %v; want only the live one", left, err)
		}
	}, auth.IdleTimeout(2*time.Hour), auth.Lifetime(24*time.Hour))
}

func TestRememberedSessions(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		kept := a.login(t, "1&remember", nil)
		if kept.MaxAge != 30*24*3600 || !kept.Secure || !kept.HttpOnly {
			t.Fatalf("cookie = %+v; want a secure cookie kept for 30 days", kept)
		}
		ended := a.login(t, "2&remember", nil)
		idle := a.login(t, "3", nil)
		live := a.login(t, "4", nil)
		hour := time.Hour.Milliseconds()
		now := time.Now().UnixMilli()
		// Away for longer than the idle timeout and the lifetime, which a remembered session outlasts.
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET last_seen_at = "+itoa(now-3*hour)+", created_at = "+itoa(now-25*hour)+" WHERE user_id IN ('1', '2', '3')")
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET expires_at = "+itoa(now-1)+" WHERE user_id = '2'")
		for _, c := range []struct {
			name   string
			cookie *http.Cookie
			want   int
		}{{"remembered", kept, 200}, {"remembered past its end", ended, 401}, {"idle", idle, 401}, {"live", live, 200}} {
			if code, _ := a.whoAmI(c.cookie, ""); code != c.want {
				t.Errorf("%s session = %d, want %d", c.name, code, c.want)
			}
		}
		// The requests above recorded activity, so make the remembered session look long idle again.
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET last_seen_at = "+itoa(now-3*hour)+" WHERE user_id = '1'")
		if err := a.sessions.Prune(t.Context()); err != nil {
			t.Fatal(err)
		}
		var left []string
		rows, err := a.db.Query("SELECT user_id FROM cluvarc_sessions ORDER BY user_id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			left = append(left, id)
		}
		if strings.Join(left, ",") != "1,4" {
			t.Fatalf("sessions left after Prune = %v; want the remembered and the live one", left)
		}

		// Remember keeps only a session the request just started.
		if rec := a.call(http.MethodPost, "/remember", live, ""); rec.Code != 500 || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("Remember without Login = %d with cookies %v; want 500 and no cookie", rec.Code, rec.Result().Cookies())
		}
	}, auth.IdleTimeout(2*time.Hour), auth.Lifetime(24*time.Hour))
}

func TestRememberFor(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		before := time.Now().Add(time.Hour).UnixMilli()
		if c := a.login(t, "1&remember", nil); c.MaxAge != 3600 {
			t.Fatalf("cookie Max-Age = %d, want 3600", c.MaxAge)
		}
		var expires int64
		if err := a.db.QueryRow("SELECT expires_at FROM cluvarc_sessions").Scan(&expires); err != nil || expires < before || expires > time.Now().Add(time.Hour).UnixMilli() {
			t.Fatalf("expires_at = %d, %v; want an hour from sign-in", expires, err)
		}
	}, auth.RememberFor(time.Hour))
}

func TestShortIdleTimeoutStillRecordsActivity(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		c := a.login(t, "1", nil)
		before := time.Now().UnixMilli() - 20*time.Second.Milliseconds()
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET last_seen_at = "+itoa(before))
		if code, _ := a.whoAmI(c, ""); code != 200 {
			t.Fatalf("session active 20s ago = %d", code)
		}
		var seen int64
		if err := a.db.QueryRow("SELECT last_seen_at FROM cluvarc_sessions").Scan(&seen); err != nil || seen <= before {
			t.Fatalf("last_seen_at = %d, %v; want the request recorded so the session does not expire while in use", seen, err)
		}
	}, auth.IdleTimeout(30*time.Second))
}

func TestSessionRequiredRejectsTokens(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		_, plain, err := a.tokens.Issue(t.Context(), "1", "cli", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct {
			name          string
			cookie        *http.Cookie
			authorization string
			want          int
		}{
			{"anonymous", nil, "", 401},
			{"token", nil, "Bearer " + plain, 403},
			{"session", a.login(t, "1", nil), "", 204},
		} {
			if rec := a.call(http.MethodGet, "/session-only", tt.cookie, tt.authorization); rec.Code != tt.want {
				t.Errorf("%s = %d, want %d", tt.name, rec.Code, tt.want)
			}
		}
	})
}

func TestInsecureCookieForLocalDevelopment(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		c := a.login(t, "1", nil)
		if c.Name != "session" || c.Secure || !c.HttpOnly {
			t.Fatalf("cookie = %+v", c)
		}
	}, auth.InsecureCookie())
}

func TestLoginNeedsTheMiddleware(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		if err := a.sessions.Login(t.Context(), "1"); err == nil {
			t.Fatal("Login outside the middleware should fail")
		}
		if err := auth.NewSessions(a.db).Logout(t.Context()); err == nil {
			t.Fatal("Logout outside the middleware should fail")
		}
		if rec := a.call(http.MethodPost, "/login?user=", nil, ""); rec.Code != 500 {
			t.Fatalf("login with an empty user = %d, want 500", rec.Code)
		}
	})
}

func TestTokens(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		ctx := t.Context()
		tok, plain, err := a.tokens.Issue(ctx, "7", "cli", 0)
		if err != nil || plain == "" || tok.Name != "cli" || !tok.ExpiresAt.IsZero() {
			t.Fatalf("Issue = %+v, %q, %v", tok, plain, err)
		}
		if code, body := a.whoAmI(nil, "Bearer "+plain); code != 200 || body != `{"ID":"7","TokenID":`+itoa(tok.ID)+`,"Roles":[]}` {
			t.Fatalf("/me with token = %d %s", code, body)
		}
		var stored string
		if err := a.db.QueryRow("SELECT hash FROM cluvarc_tokens").Scan(&stored); err != nil || strings.Contains(stored, plain) {
			t.Fatalf("stored %q, %v; the table must hold a digest, not the token", stored, err)
		}

		session := a.login(t, "8", nil)
		for _, header := range []string{"Bearer", "Bearer ", "bearer wrong", "Bearer " + plain + "x"} {
			rec := a.call(http.MethodGet, "/me", session, header)
			if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "invalid_token") {
				t.Errorf("Authorization %q = %d; want 401 without falling back to the session", header, rec.Code)
			}
		}
		// A scheme other than Bearer, such as a proxy's Basic, is not the app's to judge.
		for _, header := range []string{"Basic " + plain, plain} {
			if rec := a.call(http.MethodGet, "/me", session, header); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ID":"8"`) {
				t.Errorf("Authorization %q = %d %s; want the session's user", header, rec.Code, rec.Body)
			}
		}

		expiring, plainExpiring, err := a.tokens.Issue(ctx, "7", "short", time.Hour)
		if err != nil || expiring.ExpiresAt.IsZero() {
			t.Fatalf("Issue with ttl = %+v, %v", expiring, err)
		}
		dbtest.Exec(t, a.db, "UPDATE cluvarc_tokens SET expires_at = "+itoa(time.Now().UnixMilli()-1)+" WHERE id = "+itoa(expiring.ID))
		if code, _ := a.whoAmI(nil, "Bearer "+plainExpiring); code != 401 {
			t.Fatalf("expired token = %d", code)
		}

		list, err := a.tokens.List(ctx, "7")
		if err != nil || len(list) != 2 || list[0].ID != expiring.ID || list[1].LastUsedAt.IsZero() {
			t.Fatalf("List = %+v, %v; want newest first with the used token's last use", list, err)
		}
		if err := a.tokens.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		if list, err := a.tokens.List(ctx, "7"); err != nil || len(list) != 1 || list[0].ID != tok.ID {
			t.Fatalf("List after Prune = %+v, %v; want only the token without expiry", list, err)
		}
		if err := a.tokens.Revoke(ctx, "8", tok.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("revoking another user's token = %v, want sql.ErrNoRows", err)
		}
		if err := a.tokens.Revoke(ctx, "7", tok.ID); err != nil {
			t.Fatal(err)
		}
		if code, _ := a.whoAmI(nil, "Bearer "+plain); code != 401 {
			t.Fatalf("revoked token = %d", code)
		}
	})
}

func TestIssueRejectsBadInput(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		for _, tt := range []struct {
			user, name string
			ttl        time.Duration
		}{
			{"", "cli", 0},
			{"1", "", 0},
			{"1", strings.Repeat("x", 101), 0},
			{"1", "cli", -time.Second},
		} {
			if _, _, err := a.tokens.Issue(t.Context(), tt.user, tt.name, tt.ttl); err == nil {
				t.Errorf("Issue(%q, %d-character name, %s) should fail", tt.user, len(tt.name), tt.ttl)
			}
		}
	})
}

func TestRevokeUserInTransaction(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		gone := a.login(t, "1", nil)
		kept := a.login(t, "2", nil)
		_, goneToken, _ := a.tokens.Issue(t.Context(), "1", "cli", 0)
		_, keptToken, _ := a.tokens.Issue(t.Context(), "2", "cli", 0)
		err := a.db.Transaction(t.Context(), func(ctx context.Context) error {
			return auth.RevokeUser(ctx, a.db, "1")
		})
		if err != nil {
			t.Fatal(err)
		}
		checks := []struct {
			name       string
			code, want int
		}{
			{"revoked session", first(a.whoAmI(gone, "")), 401},
			{"revoked token", first(a.whoAmI(nil, "Bearer "+goneToken)), 401},
			{"other user's session", first(a.whoAmI(kept, "")), 200},
			{"other user's token", first(a.whoAmI(nil, "Bearer "+keptToken)), 200},
		}
		for _, c := range checks {
			if c.code != c.want {
				t.Errorf("%s = %d, want %d", c.name, c.code, c.want)
			}
		}
	})
}

func TestRoles(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		ctx := t.Context()
		admin := a.login(t, "1&role=admin&role=billing", nil)
		member := a.login(t, "2", nil)
		_, adminToken, err := a.tokens.Issue(ctx, "1", "cli", 0, "admin")
		if err != nil {
			t.Fatal(err)
		}
		_, editorToken, err := a.tokens.Issue(ctx, "3", "cli", 0, "editor")
		if err != nil {
			t.Fatal(err)
		}
		if code, body := a.whoAmI(admin, ""); code != 200 || !strings.Contains(body, `"Roles":["admin","billing"]`) {
			t.Fatalf("/me = %d %s; want the roles given to Login", code, body)
		}
		check := func(name string, cookie *http.Cookie, authorization string, want int) {
			t.Helper()
			if rec := a.call(http.MethodGet, "/admin", cookie, authorization); rec.Code != want {
				t.Errorf("%s: /admin = %d, want %d", name, rec.Code, want)
			}
		}
		check("anonymous", nil, "", 401)
		check("member", member, "", 403)
		check("admin session", admin, "", 204)
		check("admin token", nil, "Bearer "+adminToken, 204)
		check("editor token", nil, "Bearer "+editorToken, 204)

		// A rolled back change keeps the roles; a committed one reaches every session and token of the user only.
		for _, commit := range []bool{false, true} {
			err := a.db.Transaction(ctx, func(ctx context.Context) error {
				if err := auth.SetRoles(ctx, a.db, "1", "viewer"); err != nil {
					return err
				}
				if !commit {
					return errors.New("roll back")
				}
				return nil
			})
			if commit != (err == nil) {
				t.Fatalf("Transaction = %v", err)
			}
		}
		check("demoted session", admin, "", 403)
		check("demoted token", nil, "Bearer "+adminToken, 403)
		check("other user's token", nil, "Bearer "+editorToken, 204)
		if code, body := a.whoAmI(nil, "Bearer "+adminToken); code != 200 || !strings.Contains(body, `"Roles":["viewer"]`) {
			t.Fatalf("/me = %d %s; want the new roles", code, body)
		}

		// The column holds 1024 bytes of roles in every database.
		long := strings.Repeat("r", 1024)
		if err := auth.SetRoles(ctx, a.db, "3", long); err != nil {
			t.Fatal(err)
		}
		if code, body := a.whoAmI(nil, "Bearer "+editorToken); code != 200 || !strings.Contains(body, `"Roles":["`+long+`"]`) {
			t.Fatalf("/me with 1024 bytes of roles = %d, %d bytes", code, len(body))
		}
		for _, roles := range [][]string{{""}, {"a b"}, {"a\tb"}, {long, "r"}, {long + "r"}} {
			if err := auth.SetRoles(ctx, a.db, "3", roles...); err == nil {
				t.Errorf("SetRoles(%.20q) should fail", roles)
			}
			if _, _, err := a.tokens.Issue(ctx, "3", "cli", 0, roles...); err == nil {
				t.Errorf("Issue with roles %.20q should fail", roles)
			}
		}
		if rec := a.call(http.MethodPost, "/login?user=4&role=a+b", nil, ""); rec.Code != 500 {
			t.Errorf("Login with an invalid role = %d, want 500", rec.Code)
		}
	})
}

func TestRequireRolePanicsWithoutRoles(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("RequireRole() should panic")
		}
	}()
	auth.RequireRole()
}

func TestAuthorize(t *testing.T) {
	ownerOnly := func(_ context.Context, u auth.User, owner string) error {
		if owner == "broken" {
			return errors.New("lookup failed")
		}
		if u.ID != owner {
			return auth.ErrForbidden
		}
		return nil
	}
	ctx := auth.WithUser(t.Context(), auth.User{ID: "1"})
	tests := []struct {
		ctx   context.Context
		owner string
		want  error
	}{
		{t.Context(), "1", auth.ErrUnauthenticated},
		{ctx, "1", nil},
		{ctx, "2", auth.ErrForbidden},
	}
	for _, tt := range tests {
		if err := auth.Authorize(tt.ctx, ownerOnly, tt.owner); !errors.Is(err, tt.want) {
			t.Errorf("Authorize(owner %s) = %v, want %v", tt.owner, err, tt.want)
		}
	}
	if err := auth.Authorize(ctx, ownerOnly, "broken"); err == nil || errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("a policy's own error should pass through, got %v", err)
	}
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	r.Get("/", func(http.ResponseWriter, *http.Request) error { return auth.ErrForbidden })
	h, _ := r.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 403 {
		t.Fatalf("ErrForbidden = %d, want 403", rec.Code)
	}
}

func TestSetDurations(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		active := a.login(t, "1", nil)
		remembered := a.login(t, "2&remember", nil)
		hour := time.Hour.Milliseconds()
		// Both signed in 3 hours ago and were last seen 90 minutes ago, within the idle timeout and the lifetime.
		now := time.Now().UnixMilli()
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET created_at = "+itoa(now-3*hour)+", last_seen_at = "+itoa(now-hour-hour/2))

		// A shorter idle timeout ends the active session at once; the remembered one keeps its end.
		if err := a.sessions.SetDurations(time.Hour, 24*time.Hour, time.Hour); err != nil {
			t.Fatal(err)
		}
		if code := first(a.whoAmI(active, "")); code != 401 {
			t.Errorf("active session past a shorter idle timeout = %d, want 401", code)
		}
		if code := first(a.whoAmI(remembered, "")); code != 200 {
			t.Errorf("remembered session after shorter durations = %d, want 200", code)
		}
		if c := a.login(t, "3&remember", nil); c.MaxAge != 3600 {
			t.Errorf("cookie Max-Age of a session remembered after the change = %d, want 3600", c.MaxAge)
		}

		// Until Prune deletes it, a longer idle timeout lets the session back in for a client that kept the cookie.
		if err := a.sessions.SetDurations(2*time.Hour, 24*time.Hour, time.Hour); err != nil {
			t.Fatal(err)
		}
		if code := first(a.whoAmI(active, "")); code != 200 {
			t.Errorf("active session after a longer idle timeout = %d, want 200", code)
		}

		// Prune deletes by the new values too.
		if err := a.sessions.SetDurations(time.Hour, 2*time.Hour, time.Hour); err != nil {
			t.Fatal(err)
		}
		if code := first(a.whoAmI(active, "")); code != 401 {
			t.Errorf("active session past a shorter lifetime = %d, want 401", code)
		}
		if err := a.sessions.Prune(t.Context()); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM cluvarc_sessions WHERE user_id = '1'").Scan(&left); err != nil || left != 0 {
			t.Errorf("sessions of user 1 after Prune = %d, %v; want none", left, err)
		}

		// A duration that is not positive changes nothing.
		if err := a.sessions.SetDurations(time.Hour, 0, time.Hour); err == nil || !strings.Contains(err.Error(), "must be positive") {
			t.Errorf("SetDurations with a zero lifetime = %v, want an error", err)
		}
		if code := first(a.whoAmI(remembered, "")); code != 200 {
			t.Errorf("remembered session after a rejected change = %d, want 200", code)
		}

		// Requests read the durations while an administrator changes them.
		var changing sync.WaitGroup
		changing.Go(func() {
			for i := range 50 {
				a.sessions.SetDurations(time.Duration(i+1)*time.Hour, 24*time.Hour, time.Hour)
			}
		})
		for range 50 {
			a.whoAmI(remembered, "")
		}
		changing.Wait()
	}, auth.IdleTimeout(2*time.Hour), auth.Lifetime(24*time.Hour))
}

func TestNewSessionsRejectsBadDurations(t *testing.T) {
	for _, opt := range []auth.SessionOption{auth.IdleTimeout(0), auth.Lifetime(-time.Second), auth.RememberFor(0)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("NewSessions should panic on a non-positive duration")
				}
			}()
			auth.NewSessions(&database.DB{}, opt)
		}()
	}
}

func first(code int, _ string) int { return code }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
