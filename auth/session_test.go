package auth_test

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/internal/dbtest"
)

// loginFrom signs user in from a browser that sends userAgent.
func (a app) loginFrom(t *testing.T, user, userAgent string) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/login?user="+user, nil)
	req.Header.Set("User-Agent", userAgent)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("login = %d with cookies %v", rec.Code, cookies)
	}
	return cookies[0]
}

func (a app) sessionID(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	rec := a.call(http.MethodGet, "/session-id", cookie, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/session-id = %d", rec.Code)
	}
	return rec.Body.String()
}

func TestSessionID(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		if id := a.sessionID(t, nil); id != "" {
			t.Fatalf("SessionID without a session = %q", id)
		}
		old := a.loginFrom(t, "5", "Firefox")
		oldID := a.sessionID(t, old)

		// After Login, the request's session is the new one.
		rec := a.call(http.MethodPost, "/login-session-id", old, "")
		list, err := a.sessions.List(t.Context(), "5")
		if err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || len(list) != 1 || rec.Body.String() != list[0].ID || list[0].ID == oldID {
			t.Fatalf("SessionID after Login = %d %q, sessions %+v, old %q; want the new session", rec.Code, rec.Body.String(), list, oldID)
		}
	})
}

func TestListSessions(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		a.loginFrom(t, "7", "Firefox")
		safari := a.loginFrom(t, "7", "Safari")
		a.loginFrom(t, "8", "Chrome")
		hour := time.Hour.Milliseconds()
		now := time.Now().UnixMilli()
		// Firefox signed in 23 hours ago and was active a minute ago, so Lifetime ends it first and Safari comes first.
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET created_at = "+itoa(now-23*hour)+", last_seen_at = "+itoa(now-60_000)+" WHERE user_agent = 'Firefox'")

		list, err := a.sessions.List(t.Context(), "7")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 2 || list[0].UserAgent != "Safari" || list[1].UserAgent != "Firefox" {
			t.Fatalf("List = %+v; want Safari, then Firefox", list)
		}
		if id := a.sessionID(t, safari); list[0].ID != id {
			t.Fatalf("Safari's ID = %q; SessionID gives %q", list[0].ID, id)
		}
		if s := list[0]; !s.ExpiresAt.Equal(s.LastSeenAt.Add(auth.DefaultIdleTimeout)) {
			t.Fatalf("Safari ends at %v; want the idle timeout after %v", s.ExpiresAt, s.LastSeenAt)
		}
		if s := list[1]; !s.ExpiresAt.Equal(s.CreatedAt.Add(auth.DefaultLifetime)) {
			t.Fatalf("Firefox ends at %v; want the lifetime after %v", s.ExpiresAt, s.CreatedAt)
		}

		// An ended session is left out, and a remembered one ends when Remember's time runs out.
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET created_at = "+itoa(now-25*hour)+" WHERE user_agent = 'Firefox'")
		dbtest.Exec(t, a.db, "UPDATE cluvarc_sessions SET expires_at = "+itoa(now+hour)+" WHERE user_agent = 'Safari'")
		list, err = a.sessions.List(t.Context(), "7")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].UserAgent != "Safari" || list[0].ExpiresAt.UnixMilli() != now+hour {
			t.Fatalf("List = %+v; want only Safari, ending in an hour", list)
		}
	})
}

func TestRevokeSession(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		mine := a.loginFrom(t, "7", "Firefox")
		other := a.loginFrom(t, "8", "Chrome")
		id := a.sessionID(t, mine)

		if err := a.sessions.Revoke(t.Context(), "8", id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Revoke of another user's session = %v; want sql.ErrNoRows", err)
		}
		if code, _ := a.whoAmI(mine, ""); code != http.StatusOK {
			t.Fatalf("another user ended the session: /me = %d", code)
		}
		if err := a.sessions.Revoke(t.Context(), "7", id); err != nil {
			t.Fatal(err)
		}
		if code, _ := a.whoAmI(mine, ""); code != http.StatusUnauthorized {
			t.Fatalf("the revoked session still works: /me = %d", code)
		}
		if code, _ := a.whoAmI(other, ""); code != http.StatusOK {
			t.Fatalf("Revoke ended another session: /me = %d", code)
		}
	})
}

func TestRevokeOtherSessions(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		if rec := a.call(http.MethodPost, "/revoke-others", nil, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("RevokeOthers without a session = %d; want 401", rec.Code)
		}
		kept := a.loginFrom(t, "7", "Firefox")
		ended := a.loginFrom(t, "7", "Safari")
		other := a.loginFrom(t, "8", "Chrome")
		if rec := a.call(http.MethodPost, "/revoke-others", kept, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("RevokeOthers = %d", rec.Code)
		}
		for _, c := range []struct {
			name   string
			cookie *http.Cookie
			want   int
		}{{"the request's own", kept, 200}, {"the user's other", ended, 401}, {"another user's", other, 200}} {
			if code, _ := a.whoAmI(c.cookie, ""); code != c.want {
				t.Errorf("%s session: /me = %d; want %d", c.name, code, c.want)
			}
		}
	})
}

func TestUserAgentFitsTheColumn(t *testing.T) {
	run(t, func(t *testing.T, a app) {
		a.loginFrom(t, "7", "\x01bad \xff"+strings.Repeat("é", 300))
		list, err := a.sessions.List(t.Context(), "7")
		if err != nil {
			t.Fatal(err)
		}
		// Control characters go, invalid UTF-8 becomes U+FFFD, and 255 characters remain.
		want := "bad \uFFFD" + strings.Repeat("é", 250)
		if len(list) != 1 || list[0].UserAgent != want {
			t.Fatalf("List = %+v; want the user agent %q", list, want)
		}
	})
}
