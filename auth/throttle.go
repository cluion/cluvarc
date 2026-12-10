package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/web"
)

// Defaults for NewThrottle.
const (
	DefaultMaxAttempts = 5
	DefaultWindow      = 15 * time.Minute
)

// ErrTooManyAttempts is the cause of the error that Attempt returns for a key that has used up its attempts: a *web.Error with 429 and Retry-After, which errors.Is matches to it.
var ErrTooManyAttempts = errors.New("auth: too many sign-in attempts")

// Throttle limits sign-in attempts per account, however many addresses they come from; web.RateLimit with web.ClientIP limits each address.
// The counts live in cluvarc_auth_attempts, which Migrations creates, so every process shares them and restarts keep them.
type Throttle struct {
	db     *sql.DB
	max    int
	window time.Duration
	// SQL for the dialect, built once.
	reserve, insert, reset, prune, start string
}

// ThrottleOption configures a Throttle.
type ThrottleOption func(*Throttle)

// MaxAttempts sets how many attempts a key gets in each window, DefaultMaxAttempts by default.
func MaxAttempts(n int) ThrottleOption { return func(t *Throttle) { t.max = n } }

// Window sets how long a key's attempts count from its first one, DefaultWindow by default; a key that used them up waits until the window ends.
func Window(d time.Duration) ThrottleOption { return func(t *Throttle) { t.window = d } }

// NewThrottle creates the throttle; it panics on a nil database or a limit that is not positive.
func NewThrottle(db *database.DB, opts ...ThrottleOption) *Throttle {
	if db == nil {
		panic("auth: NewThrottle requires a database")
	}
	t := &Throttle{db: db.DB, max: DefaultMaxAttempts, window: DefaultWindow}
	for _, opt := range opts {
		opt(t)
	}
	if t.max <= 0 || t.window <= 0 {
		panic(fmt.Sprintf("auth: Throttle needs a positive limit and window, got %d per %s", t.max, t.window))
	}
	d := db.Dialect()
	p := d.Placeholder
	// MySQL assigns from left to right, so attempts must come before window_start, whose old value it reads.
	t.reserve = "UPDATE cluvarc_auth_attempts SET attempts = CASE WHEN window_start <= " + p(1) + " THEN 1 ELSE attempts + 1 END, " +
		"window_start = CASE WHEN window_start <= " + p(2) + " THEN " + p(3) + " ELSE window_start END " +
		"WHERE key_hash = " + p(4) + " AND (window_start <= " + p(5) + " OR attempts < " + p(6) + ")"
	t.insert = "INSERT INTO cluvarc_auth_attempts (key_hash, attempts, window_start) VALUES (" + p(1) + ", 1, " + p(2) + ") ON CONFLICT DO NOTHING"
	if d == database.MySQL {
		t.insert = "INSERT IGNORE INTO cluvarc_auth_attempts (key_hash, attempts, window_start) VALUES (?, 1, ?)"
	}
	t.reset = "DELETE FROM cluvarc_auth_attempts WHERE key_hash = " + p(1)
	t.prune = "DELETE FROM cluvarc_auth_attempts WHERE window_start <= " + p(1)
	t.start = "SELECT window_start FROM cluvarc_auth_attempts WHERE key_hash = " + p(1)
	return t
}

// Attempt runs check, which verifies the credentials given for key, such as an email address, unless key has used up its attempts.
// It returns check's result, or an error matching ErrTooManyAttempts, without running check, that tells the client when the key's window ends.
// Each attempt counts before check runs, so parallel requests cannot go over the limit; one that succeeds clears the count.
// Keys are compared in lower case and stored only as a hash. Attempts for unknown accounts count too, so the responses do not tell which accounts exist.
// Anyone can use up an account's attempts by guessing wrong, which keeps its owner out until the window ends; keep the window short.
// The counts are written outside the transaction in ctx, so a rollback does not undo them; call it outside a transaction, since with SQLite it may wait for the transaction's lock.
func (t *Throttle) Attempt(ctx context.Context, key string, check func() (bool, error)) (bool, error) {
	k := digest(strings.ToLower(key))
	now := time.Now()
	ok, err := t.take(ctx, k, now)
	if err != nil {
		return false, fmt.Errorf("auth: Throttle: count the attempt: %w", err)
	}
	if !ok {
		return false, t.tooMany(ctx, k, now)
	}
	if ok, err = check(); err != nil || !ok {
		return false, err
	}
	if _, err := t.db.ExecContext(ctx, t.reset, k); err != nil {
		return false, fmt.Errorf("auth: Throttle: clear the attempts: %w", err)
	}
	return true, nil
}

// tooMany returns the 429 error for key k, with the seconds until its window ends.
func (t *Throttle) tooMany(ctx context.Context, k string, now time.Time) error {
	// Without a row, the window has just ended, so the client can try again at once.
	var wait time.Duration
	var start int64
	err := t.db.QueryRowContext(ctx, t.start, k).Scan(&start)
	switch {
	case err == nil:
		wait = time.UnixMilli(start).Add(t.window).Sub(now)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("auth: Throttle: read the window: %w", err)
	}
	return &web.Error{
		Status: http.StatusTooManyRequests,
		Detail: "too many sign-in attempts, try again later",
		Err:    ErrTooManyAttempts,
		Header: http.Header{"Retry-After": {strconv.FormatFloat(max(1, math.Ceil(wait.Seconds())), 'f', 0, 64)}},
	}
}

// take counts an attempt for key k at now and reports whether it is within the limit; a window that has ended starts again.
func (t *Throttle) take(ctx context.Context, k string, now time.Time) (bool, error) {
	edge := now.Add(-t.window).UnixMilli()
	// Rows of ended windows count for nothing, so deleting them keeps keys that are tried once from piling up.
	if _, err := t.db.ExecContext(ctx, t.prune, edge); err != nil {
		return false, err
	}
	n, err := t.exec(ctx, t.reserve, edge, edge, now.UnixMilli(), k, edge, t.max)
	if err != nil || n == 1 {
		return n == 1, err
	}
	// The key has no row yet, or has used up its attempts; a row that a parallel attempt has just added is tried once more.
	if n, err = t.exec(ctx, t.insert, k, now.UnixMilli()); err != nil || n == 1 {
		return n == 1, err
	}
	n, err = t.exec(ctx, t.reserve, edge, edge, now.UnixMilli(), k, edge, t.max)
	return n == 1, err
}

func (t *Throttle) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := t.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
