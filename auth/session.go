package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/web"
)

// Session defaults.
const (
	DefaultIdleTimeout = 2 * time.Hour
	DefaultLifetime    = 24 * time.Hour
)

// touchInterval limits how often a session's last activity is written; with an idle timeout under 10 minutes, a tenth of it is used.
const touchInterval = time.Minute

type sessionRow struct {
	ID         string `db:"id,pk"`
	UserID     string `db:"user_id"`
	CreatedAt  int64  `db:"created_at"`
	LastSeenAt int64  `db:"last_seen_at"`
}

var sessionRows = database.MustTable[sessionRow]("cluvarc_sessions")

// Sessions keeps users signed in with a cookie that refers to a row in cluvarc_sessions.
type Sessions struct {
	db       *database.DB
	idle     time.Duration
	lifetime time.Duration
	cookie   string
	secure   bool
}

// SessionOption configures Sessions.
type SessionOption func(*Sessions)

// IdleTimeout ends a session after this long without requests, DefaultIdleTimeout by default.
func IdleTimeout(d time.Duration) SessionOption { return func(s *Sessions) { s.idle = d } }

// Lifetime ends a session this long after sign-in however active it is, DefaultLifetime by default.
func Lifetime(d time.Duration) SessionOption { return func(s *Sessions) { s.lifetime = d } }

// InsecureCookie lets the cookie travel over plain HTTP, for local development and tests only.
// The cookie is then named "session" instead of "__Host-session", since that prefix requires Secure.
// Without it, Chromium, Firefox and Go's cookiejar still send the cookie to http://localhost and http://127.0.0.1, but WebKit does not.
// No client sends it over plain HTTP to any other host, such as a LAN address or a made-up host in a test.
func InsecureCookie() SessionOption {
	return func(s *Sessions) { s.secure, s.cookie = false, "session" }
}

// NewSessions creates the session manager; it panics on a nil database or a non-positive duration.
func NewSessions(db *database.DB, opts ...SessionOption) *Sessions {
	if db == nil {
		panic("auth: NewSessions requires a database")
	}
	s := &Sessions{db: db, idle: DefaultIdleTimeout, lifetime: DefaultLifetime, cookie: "__Host-session", secure: true}
	for _, opt := range opts {
		opt(s)
	}
	if s.idle <= 0 || s.lifetime <= 0 {
		panic(fmt.Sprintf("auth: session durations must be positive, got idle %s and lifetime %s", s.idle, s.lifetime))
	}
	return s
}

// state is the request's session: the current row and the cookie change to send with the response.
type state struct {
	s       *Sessions
	current string
	set     string
	clear   bool
}

type stateKey struct{}

// Middleware identifies the user from the session cookie, unless an earlier middleware already did, and enables Login and Logout.
// An invalid or expired cookie is treated as no session and removed.
func (s *Sessions) Middleware(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		st := &state{s: s}
		if c, err := r.Cookie(s.cookie); err == nil {
			row, ok, err := s.load(ctx, c.Value)
			if err != nil {
				return err
			}
			if ok {
				st.current = row.ID
				if _, known := UserFrom(ctx); !known {
					ctx = WithUser(ctx, User{ID: row.UserID})
				}
			} else {
				st.clear = true
			}
		}
		ctx = context.WithValue(ctx, stateKey{}, st)
		cw := &cookieWriter{ResponseWriter: w, st: st}
		err := next(cw, r.WithContext(ctx))
		if err == nil {
			// A handler that writes nothing gets an implicit 200 that bypasses cw, so add the cookie now.
			cw.apply(http.StatusOK)
		}
		return err
	}
}

// load returns the live session for a cookie value and records the activity.
func (s *Sessions) load(ctx context.Context, value string) (sessionRow, bool, error) {
	row, err := sessionRows.Find(ctx, s.db, digest(value))
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, fmt.Errorf("auth: load session: %w", err)
	}
	now := time.Now().UnixMilli()
	if now-row.LastSeenAt >= s.idle.Milliseconds() || now-row.CreatedAt >= s.lifetime.Milliseconds() {
		return row, false, nil
	}
	if now-row.LastSeenAt >= min(touchInterval, s.idle/10).Milliseconds() {
		if _, err := sessionRows.Query(s.db).Where("id", row.ID).Update(ctx, map[string]any{"last_seen_at": now}); err != nil {
			return row, false, fmt.Errorf("auth: touch session: %w", err)
		}
	}
	return row, true, nil
}

// Login signs userID in with a new session and ends the request's current one, so a session ID planted before sign-in is useless.
// The cookie is sent when the response starts, unless its status is 400 or higher.
// So if the handler returns an error, or middleware turns one into an error page, no cookie is sent and the previous session has already ended, so the user is signed out.
// A response the handler started before failing, such as a redirect, carries the cookie.
func (s *Sessions) Login(ctx context.Context, userID string) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if userID == "" {
		return errors.New("auth: Login with an empty user ID")
	}
	value := rand.Text()
	now := time.Now().UnixMilli()
	row := sessionRow{ID: digest(value), UserID: userID, CreatedAt: now, LastSeenAt: now}
	err = s.db.Transaction(ctx, func(ctx context.Context) error {
		if err := sessionRows.Insert(ctx, s.db, &row); err != nil {
			return err
		}
		if st.current == "" {
			return nil
		}
		_, err := sessionRows.Query(s.db).Where("id", st.current).Delete(ctx)
		return err
	})
	if err != nil {
		return fmt.Errorf("auth: login: %w", err)
	}
	st.current, st.set, st.clear = row.ID, value, false
	return nil
}

// Logout ends the request's session and removes the cookie.
func (s *Sessions) Logout(ctx context.Context) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if st.current != "" {
		if _, err := sessionRows.Query(s.db).Where("id", st.current).Delete(ctx); err != nil {
			return fmt.Errorf("auth: logout: %w", err)
		}
	}
	st.current, st.set, st.clear = "", "", true
	return nil
}

// Prune deletes expired sessions; schedule it, such as daily.
func (s *Sessions) Prune(ctx context.Context) error {
	now := time.Now().UnixMilli()
	if _, err := sessionRows.Query(s.db).WhereOp("last_seen_at", database.Le, now-s.idle.Milliseconds()).Delete(ctx); err != nil {
		return fmt.Errorf("auth: prune sessions: %w", err)
	}
	if _, err := sessionRows.Query(s.db).WhereOp("created_at", database.Le, now-s.lifetime.Milliseconds()).Delete(ctx); err != nil {
		return fmt.Errorf("auth: prune sessions: %w", err)
	}
	return nil
}

func (s *Sessions) state(ctx context.Context) (*state, error) {
	st, ok := ctx.Value(stateKey{}).(*state)
	if !ok || st.s != s {
		return nil, errors.New("auth: Login and Logout need a request that went through this Sessions' Middleware")
	}
	return st, nil
}

// cookieWriter adds the session cookie change when the response starts.
type cookieWriter struct {
	http.ResponseWriter
	st      *state
	applied bool
}

func (w *cookieWriter) apply(status int) {
	if w.applied {
		return
	}
	w.applied = true
	s := w.st.s
	c := &http.Cookie{Name: s.cookie, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode}
	switch {
	case w.st.set != "" && status < http.StatusBadRequest:
		c.Value = w.st.set
	case w.st.clear:
		c.MaxAge = -1
	default:
		return
	}
	w.Header().Add("Set-Cookie", c.String())
	// A shared cache must not hand this cookie to someone else.
	w.Header().Set("Cache-Control", "no-store")
}

func (w *cookieWriter) WriteHeader(code int) {
	// An informational status, such as 103 Early Hints, comes before the real one, which decides on the cookie.
	if code >= http.StatusOK || code == http.StatusSwitchingProtocols {
		w.apply(code)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *cookieWriter) Write(b []byte) (int, error) {
	w.apply(http.StatusOK)
	return w.ResponseWriter.Write(b)
}

// FlushError lets http.ResponseController flush without losing the cookie.
func (w *cookieWriter) FlushError() error {
	w.apply(http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController access to the underlying writer.
func (w *cookieWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
