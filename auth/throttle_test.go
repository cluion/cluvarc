package auth_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/web"
)

func runThrottle(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		m, err := migration.New(db, auth.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		fn(t, db)
	})
}

// attempt tries key with credentials that are valid when ok is true, and reports what Attempt returned and whether check ran.
func attempt(t *testing.T, th *auth.Throttle, key string, ok bool) (got, ran bool, err error) {
	t.Helper()
	got, err = th.Attempt(t.Context(), key, func() (bool, error) {
		ran = true
		return ok, nil
	})
	return got, ran, err
}

func TestThrottleLimitsAttemptsPerKey(t *testing.T) {
	runThrottle(t, func(t *testing.T, db *database.DB) {
		th := auth.NewThrottle(db, auth.MaxAttempts(3), auth.Window(time.Hour))
		for i := range 3 {
			if got, ran, err := attempt(t, th, "alice@example.com", false); got || err != nil || !ran {
				t.Fatalf("failure %d = %v, %v, check ran %v; want false, nil, ran", i+1, got, err, ran)
			}
		}
		// The window started ten minutes ago, so it ends in fifty.
		if _, err := db.ExecContext(t.Context(), "UPDATE cluvarc_auth_attempts SET window_start = window_start - 600000"); err != nil {
			t.Fatal(err)
		}
		// Upper case is the same key, and the right password does not help once the attempts are used up.
		got, ran, err := attempt(t, th, "ALICE@example.com", true)
		if got || !errors.Is(err, auth.ErrTooManyAttempts) || ran {
			t.Fatalf("fourth attempt = %v, %v, check ran %v; want ErrTooManyAttempts without check", got, err, ran)
		}
		var we *web.Error
		if !errors.As(err, &we) || we.Status != http.StatusTooManyRequests {
			t.Fatalf("error = %#v, want a 429 *web.Error", err)
		}
		if s, err := strconv.Atoi(we.Header.Get("Retry-After")); err != nil || s < 2990 || s > 3000 {
			t.Fatalf("Retry-After = %q, want about 3000", we.Header.Get("Retry-After"))
		}
		if got, _, err := attempt(t, th, "bob@example.com", true); !got || err != nil {
			t.Fatalf("another key = %v, %v; want it unaffected", got, err)
		}
	})
}

func TestThrottleSuccessClearsTheCount(t *testing.T) {
	runThrottle(t, func(t *testing.T, db *database.DB) {
		th := auth.NewThrottle(db, auth.MaxAttempts(3), auth.Window(time.Hour))
		for _, ok := range []bool{false, false, true, false, false, false} {
			if _, _, err := attempt(t, th, "alice@example.com", ok); err != nil {
				t.Fatalf("attempt with ok = %v: %v; a success should give three attempts again", ok, err)
			}
		}
		if _, _, err := attempt(t, th, "alice@example.com", true); !errors.Is(err, auth.ErrTooManyAttempts) {
			t.Fatalf("attempt after three more failures = %v, want ErrTooManyAttempts", err)
		}
	})
}

func TestThrottleWindowEnds(t *testing.T) {
	runThrottle(t, func(t *testing.T, db *database.DB) {
		const window = 300 * time.Millisecond
		th := auth.NewThrottle(db, auth.MaxAttempts(2), auth.Window(window))
		for _, key := range []string{"alice@example.com", "alice@example.com", "once@example.com"} {
			attempt(t, th, key, false)
		}
		if _, _, err := attempt(t, th, "alice@example.com", true); !errors.Is(err, auth.ErrTooManyAttempts) {
			t.Fatalf("attempt in the window = %v, want ErrTooManyAttempts", err)
		}
		time.Sleep(window + 50*time.Millisecond)
		if _, ran, err := attempt(t, th, "alice@example.com", false); !ran || err != nil {
			t.Fatalf("attempt after the window = %v, check ran %v; want it to run", err, ran)
		}
		// The ended window of the key tried once is deleted rather than kept.
		var rows int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM cluvarc_auth_attempts").Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("rows = %d, %v; want only the current key's", rows, err)
		}
	})
}

func TestThrottleCountsParallelAttempts(t *testing.T) {
	runThrottle(t, func(t *testing.T, db *database.DB) {
		th := auth.NewThrottle(db, auth.MaxAttempts(5), auth.Window(time.Hour))
		var checks atomic.Int32
		var wg sync.WaitGroup
		for range 30 {
			wg.Go(func() {
				_, err := th.Attempt(context.Background(), "alice@example.com", func() (bool, error) {
					checks.Add(1)
					time.Sleep(50 * time.Millisecond)
					return false, nil
				})
				if err != nil && !errors.Is(err, auth.ErrTooManyAttempts) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if checks.Load() != 5 {
			t.Fatalf("30 parallel attempts checked the password %d times, want 5", checks.Load())
		}
	})
}

func TestThrottleCountsSurviveRollback(t *testing.T) {
	runThrottle(t, func(t *testing.T, db *database.DB) {
		th := auth.NewThrottle(db, auth.MaxAttempts(2), auth.Window(time.Hour))
		for range 2 {
			err := db.Transaction(t.Context(), func(ctx context.Context) error {
				th.Attempt(ctx, "alice@example.com", func() (bool, error) { return false, nil })
				return errors.New("roll back")
			})
			if err == nil {
				t.Fatal("the transaction should fail")
			}
		}
		if _, _, err := attempt(t, th, "alice@example.com", true); !errors.Is(err, auth.ErrTooManyAttempts) {
			t.Fatalf("attempt after two rolled back failures = %v, want ErrTooManyAttempts", err)
		}
	})
}

func TestNewThrottlePanics(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	for name, f := range map[string]func(){
		"nil database": func() { auth.NewThrottle(nil) },
		"zero limit":   func() { auth.NewThrottle(db, auth.MaxAttempts(0)) },
		"zero window":  func() { auth.NewThrottle(db, auth.Window(0)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: NewThrottle should panic", name)
				}
			}()
			f()
		}()
	}
}
