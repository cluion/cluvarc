package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/web"
)

// Session defaults.
const (
	DefaultIdleTimeout = 2 * time.Hour
	DefaultLifetime    = 24 * time.Hour
	DefaultRememberFor = 30 * 24 * time.Hour
)

// Flash limits: a message is at most maxFlash bytes, and its cookie lasts flashAge seconds, enough for a redirect but not for an unrelated later page.
const (
	maxFlash = 1024
	flashAge = 60
)

// touchInterval limits how often a session's last activity is written; with an idle timeout under 10 minutes, a tenth of it is used.
const touchInterval = time.Minute

// maxUserAgent matches the user_agent column.
const maxUserAgent = 255

type sessionRow struct {
	ID         string `db:"id,pk"`
	UserID     string `db:"user_id"`
	Roles      string `db:"roles"`
	UserAgent  string `db:"user_agent"`
	CreatedAt  int64  `db:"created_at"`
	LastSeenAt int64  `db:"last_seen_at"`
	// ExpiresAt is when a session that Remember kept ends, or 0 for one that IdleTimeout and Lifetime end.
	ExpiresAt int64 `db:"expires_at"`
}

var sessionRows = database.MustTable[sessionRow]("cluvarc_sessions")

// Session describes a signed-in session, such as for a list of the user's devices.
type Session struct {
	// ID is a digest of the cookie value, which cannot be used to sign in; SessionID gives the request's own.
	ID string `json:"id"`
	// UserAgent is the User-Agent header sent at sign-in, cut to 255 characters; the client chose it, so show it as text.
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	// ExpiresAt is when the session ends without another request; activity is recorded at most once a minute, so it can be up to a minute early.
	ExpiresAt time.Time `json:"expires_at"`
}

// Sessions keeps users signed in with a cookie that refers to a row in cluvarc_sessions.
type Sessions struct {
	db *database.DB
	// durations is replaced whole by SetDurations, so a request reads one consistent set.
	durations atomic.Pointer[durations]
	options   durations // set by the options, before NewSessions stores it
	cookie    string
	flash     string
	secure    bool
}

// durations are how long sessions last: IdleTimeout, Lifetime and RememberFor.
type durations struct{ idle, lifetime, remember time.Duration }

func (d durations) check() error {
	if d.idle <= 0 || d.lifetime <= 0 || d.remember <= 0 {
		return fmt.Errorf("auth: session durations must be positive, got idle %s, lifetime %s and remember %s", d.idle, d.lifetime, d.remember)
	}
	return nil
}

// SessionOption configures Sessions.
type SessionOption func(*Sessions)

// IdleTimeout ends a session after this long without requests, DefaultIdleTimeout by default.
func IdleTimeout(d time.Duration) SessionOption { return func(s *Sessions) { s.options.idle = d } }

// Lifetime ends a session this long after sign-in however active it is, DefaultLifetime by default.
func Lifetime(d time.Duration) SessionOption { return func(s *Sessions) { s.options.lifetime = d } }

// RememberFor sets how long a session that Remember keeps lasts from sign-in, DefaultRememberFor by default.
// Browsers keep a cookie for at most 400 days.
func RememberFor(d time.Duration) SessionOption { return func(s *Sessions) { s.options.remember = d } }

// InsecureCookie lets the cookies travel over plain HTTP, for local development and tests only.
// The cookies are then named "session" and "flash" instead of "__Host-session" and "__Host-flash", since that prefix requires Secure.
// Without it, Chromium, Firefox and Go's cookiejar still send the cookie to http://localhost and http://127.0.0.1, but WebKit does not.
// No client sends it over plain HTTP to any other host, such as a LAN address or a made-up host in a test.
func InsecureCookie() SessionOption {
	return func(s *Sessions) { s.secure, s.cookie, s.flash = false, "session", "flash" }
}

// NewSessions creates the session manager; it panics on a nil database or a duration that is not positive.
func NewSessions(db *database.DB, opts ...SessionOption) *Sessions {
	if db == nil {
		panic("auth: NewSessions requires a database")
	}
	s := &Sessions{db: db, options: durations{DefaultIdleTimeout, DefaultLifetime, DefaultRememberFor}, cookie: "__Host-session", flash: "__Host-flash", secure: true}
	for _, opt := range opts {
		opt(s)
	}
	if err := s.options.check(); err != nil {
		panic(err.Error())
	}
	d := s.options
	s.durations.Store(&d)
	return s
}

// SetDurations replaces the durations that IdleTimeout, Lifetime and RememberFor set, while the app runs, such as after an administrator changes them.
// It returns an error and changes nothing if one is not positive.
// Sessions that the idle timeout and lifetime end follow the new values from their next request, so a shorter one signs out the users already past it,
// and a longer one lets back in a session that ended under the old values, unless a request already removed its cookie or Prune deleted it.
// A session that Remember kept still ends when it was set to; the new RememberFor applies to the sessions remembered from now on.
func (s *Sessions) SetDurations(idle, lifetime, remember time.Duration) error {
	d := durations{idle, lifetime, remember}
	if err := d.check(); err != nil {
		return err
	}
	s.durations.Store(&d)
	return nil
}

// state is the request's session: the current row, its user, and the cookie changes to send with the response.
type state struct {
	s         *Sessions
	current   string
	user      string
	userAgent string
	set       string
	maxAge    int
	clear     bool
	// The flash message the request brought, whether it had a flash cookie and TakeFlash removed it, and the message to send.
	flashIn  string
	hasFlash bool
	taken    bool
	flashOut string
}

type stateKey struct{}

// Middleware identifies the user from the session cookie, unless an earlier middleware already did, and enables Login and Logout.
// An invalid or expired cookie is treated as no session and removed.
func (s *Sessions) Middleware(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		st := &state{s: s, userAgent: r.UserAgent()}
		if c, err := r.Cookie(s.cookie); err == nil {
			row, ok, err := s.load(ctx, c.Value)
			if err != nil {
				return err
			}
			if ok {
				st.current, st.user = row.ID, row.UserID
				if _, known := UserFrom(ctx); !known {
					ctx = WithUser(ctx, User{ID: row.UserID, Roles: strings.Fields(row.Roles)})
				}
			} else {
				st.clear = true
			}
		}
		if c, err := r.Cookie(s.flash); err == nil {
			// A value that does not decode, which only the client could have written, reads as no message and is still removed by TakeFlash.
			b, _ := base64.RawURLEncoding.DecodeString(c.Value)
			st.flashIn, st.hasFlash = string(b), true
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
	if now >= s.end(row) {
		return row, false, nil
	}
	if now-row.LastSeenAt >= min(touchInterval, s.durations.Load().idle/10).Milliseconds() {
		if _, err := sessionRows.Query(s.db).Where("id", row.ID).Update(ctx, map[string]any{"last_seen_at": now}); err != nil {
			return row, false, fmt.Errorf("auth: touch session: %w", err)
		}
	}
	return row, true, nil
}

// end returns when row's session ends, in Unix milliseconds: when Remember's time runs out, or else after IdleTimeout without requests or Lifetime after sign-in, whichever comes first.
func (s *Sessions) end(row sessionRow) int64 {
	if row.ExpiresAt != 0 {
		return row.ExpiresAt
	}
	d := s.durations.Load()
	return min(row.LastSeenAt+d.idle.Milliseconds(), row.CreatedAt+d.lifetime.Milliseconds())
}

// Login signs userID in with a new session that carries roles, and ends the request's current one, so a session ID planted before sign-in is useless.
// The cookie is sent when the response starts, unless its status is 400 or higher.
// So if the handler returns an error, or middleware turns one into an error page, no cookie is sent and the previous session has already ended, so the user is signed out.
// A response the handler started before failing, such as a redirect, carries the cookie.
func (s *Sessions) Login(ctx context.Context, userID string, roles ...string) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if userID == "" {
		return errors.New("auth: Login with an empty user ID")
	}
	joined, err := joinRoles(roles)
	if err != nil {
		return err
	}
	value := rand.Text()
	now := time.Now().UnixMilli()
	row := sessionRow{ID: digest(value), UserID: userID, Roles: joined, UserAgent: cleanUserAgent(st.userAgent), CreatedAt: now, LastSeenAt: now}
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
	st.current, st.user, st.set, st.maxAge, st.clear = row.ID, userID, value, 0, false
	return nil
}

// cleanUserAgent fits a User-Agent header into the user_agent column: valid UTF-8 without control characters, at most maxUserAgent characters.
func cleanUserAgent(ua string) string {
	ua = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(ua, "\uFFFD"))
	if utf8.RuneCountInString(ua) > maxUserAgent {
		ua = string([]rune(ua)[:maxUserAgent])
	}
	return ua
}

// Remember keeps the session that Login started in this request for RememberFor, however long the user is away, with a cookie that outlives the browser, such as when the user ticks "remember me".
// A remembered session ends only then, or with Logout or RevokeUser; ask for the password again before changes such as a new email address.
func (s *Sessions) Remember(ctx context.Context) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if st.set == "" {
		return errors.New("auth: Remember needs a session that Login started in this request")
	}
	remember := s.durations.Load().remember
	expires := time.Now().Add(remember).UnixMilli()
	if _, err := sessionRows.Query(s.db).Where("id", st.current).Update(ctx, map[string]any{"expires_at": expires}); err != nil {
		return fmt.Errorf("auth: remember session: %w", err)
	}
	st.maxAge = int(remember / time.Second)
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
	st.current, st.user, st.set, st.clear = "", "", "", true
	return nil
}

// SessionID returns the ID of the request's session, as Session.ID gives it; after Login, it is the new session's.
// It reports false when the request has no live session cookie.
func SessionID(ctx context.Context) (string, bool) {
	st, ok := ctx.Value(stateKey{}).(*state)
	if !ok || st.current == "" {
		return "", false
	}
	return st.current, true
}

// List returns the user's sessions that have not ended, most recently active first.
func (s *Sessions) List(ctx context.Context, userID string) ([]Session, error) {
	rows, err := sessionRows.Query(s.db).Where("user_id", userID).OrderBy("last_seen_at", database.Desc).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: list sessions: %w", err)
	}
	now := time.Now().UnixMilli()
	sessions := make([]Session, 0, len(rows))
	for _, r := range rows {
		if end := s.end(r); now < end {
			sessions = append(sessions, Session{ID: r.ID, UserAgent: r.UserAgent, CreatedAt: fromMilli(r.CreatedAt), LastSeenAt: fromMilli(r.LastSeenAt), ExpiresAt: fromMilli(end)})
		}
	}
	return sessions, nil
}

// Revoke ends one of the user's sessions, such as a device picked from List; the error wraps sql.ErrNoRows when the user has no such session.
// It leaves the cookie alone, so end the request's own session with Logout instead.
func (s *Sessions) Revoke(ctx context.Context, userID, id string) error {
	n, err := sessionRows.Query(s.db).Where("id", id).Where("user_id", userID).Delete(ctx)
	if err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("auth: revoke session: %w", sql.ErrNoRows)
	}
	return nil
}

// RevokeOthers ends the user's other sessions and keeps the request's own, such as after a password change; API tokens stay.
// Without a session in the request it returns ErrUnauthenticated.
func (s *Sessions) RevokeOthers(ctx context.Context) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if st.current == "" {
		return ErrUnauthenticated
	}
	if _, err := sessionRows.Query(s.db).Where("user_id", st.user).WhereOp("id", database.Ne, st.current).Delete(ctx); err != nil {
		return fmt.Errorf("auth: revoke other sessions: %w", err)
	}
	return nil
}

// SetFlash keeps msg, such as "Note saved.", for the next page the browser loads, which reads it with TakeFlash; call it before redirecting.
// The message travels in a cookie for up to a minute, sent with the response unless its status is 400 or higher; it is at most 1024 bytes.
// Show it as text, as html/template does: a client can change its own cookies.
func (s *Sessions) SetFlash(ctx context.Context, msg string) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if msg == "" || len(msg) > maxFlash {
		return fmt.Errorf("auth: SetFlash needs a message of 1 to %d bytes, got %d", maxFlash, len(msg))
	}
	st.flashOut = msg
	return nil
}

// TakeFlash returns the message an earlier response set with SetFlash, or "", and removes it, so it shows once.
func (s *Sessions) TakeFlash(ctx context.Context) (string, error) {
	st, err := s.state(ctx)
	if err != nil {
		return "", err
	}
	msg := st.flashIn
	st.flashIn, st.taken = "", st.hasFlash
	return msg, nil
}

// Prune deletes expired sessions; schedule it, such as daily.
func (s *Sessions) Prune(ctx context.Context) error {
	now := time.Now().UnixMilli()
	d := s.durations.Load()
	rows := sessionRows.Query(s.db)
	for _, q := range []database.Query[sessionRow]{
		rows.Where("expires_at", 0).WhereOp("last_seen_at", database.Le, now-d.idle.Milliseconds()),
		rows.Where("expires_at", 0).WhereOp("created_at", database.Le, now-d.lifetime.Milliseconds()),
		rows.WhereOp("expires_at", database.Gt, 0).WhereOp("expires_at", database.Le, now),
	} {
		if _, err := q.Delete(ctx); err != nil {
			return fmt.Errorf("auth: prune sessions: %w", err)
		}
	}
	return nil
}

func (s *Sessions) state(ctx context.Context) (*state, error) {
	st, ok := ctx.Value(stateKey{}).(*state)
	if !ok || st.s != s {
		return nil, errors.New("auth: Login, Logout, RevokeOthers and flash messages need a request that went through this Sessions' Middleware")
	}
	return st, nil
}

// cookieWriter adds the cookie changes when the response starts.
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
	st, ok := w.st, status < http.StatusBadRequest
	var cookies []*http.Cookie
	switch {
	case st.set != "" && ok:
		cookies = append(cookies, st.s.newCookie(st.s.cookie, st.set, st.maxAge))
	case st.clear:
		cookies = append(cookies, st.s.newCookie(st.s.cookie, "", -1))
	}
	switch {
	case st.flashOut != "" && ok:
		cookies = append(cookies, st.s.newCookie(st.s.flash, base64.RawURLEncoding.EncodeToString([]byte(st.flashOut)), flashAge))
	case st.taken:
		cookies = append(cookies, st.s.newCookie(st.s.flash, "", -1))
	}
	for _, c := range cookies {
		w.Header().Add("Set-Cookie", c.String())
		// A shared cache must not hand these cookies to someone else.
		w.Header().Set("Cache-Control", "no-store")
	}
}

func (s *Sessions) newCookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, MaxAge: maxAge, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode}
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
