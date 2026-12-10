package queue_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/logging"
	"github.com/cluion/cluvarc/queue"
)

var discard = slog.New(slog.DiscardHandler)

// jobRow reads cluvarc_jobs to check what the worker recorded.
type jobRow struct {
	ID            int64  `db:"id,pk"`
	Job           string `db:"job"`
	Status        string `db:"status"`
	Attempts      int    `db:"attempts"`
	LastError     string `db:"last_error"`
	ReservedUntil int64  `db:"reserved_until"`
	AvailableAt   int64  `db:"available_at"`
}

var jobRows = database.MustTable[jobRow]("cluvarc_jobs")

func run(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		m, err := migration.New(db, queue.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		fn(t, db)
	})
}

func newWorker(db *database.DB, opts ...queue.WorkerOption) *queue.Worker {
	return queue.NewWorker(db, discard, append([]queue.WorkerOption{queue.PollInterval(10 * time.Millisecond)}, opts...)...)
}

// start runs w in the background; the returned function stops it and waits for Run to return.
func start(t *testing.T, w *queue.Worker) (stop func()) {
	t.Helper()
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	return func() {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("worker did not stop")
		}
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func rows(t *testing.T, db *database.DB) []jobRow {
	t.Helper()
	list, err := jobRows.Query(db).OrderBy("id", database.Asc).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// recorder is a concurrency-safe list of handled payloads.
type recorder[T any] struct {
	mu   sync.Mutex
	seen []T
}

func (r *recorder[T]) add(v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, v)
}

func (r *recorder[T]) list() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

type greeting struct {
	Name string `json:"name"`
}

var errBoom = errors.New("boom")

func TestRunsDispatchedJobs(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		greet := queue.MustJob[greeting]("test.greet")
		other := queue.MustJob[greeting]("test.other")
		for _, name := range []string{"a", "b"} {
			if err := greet.Dispatch(ctx, db, greeting{Name: name}); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Transaction(ctx, func(ctx context.Context) error { return greet.Dispatch(ctx, db, greeting{Name: "committed"}) }); err != nil {
			t.Fatal(err)
		}
		db.Transaction(ctx, func(ctx context.Context) error {
			greet.Dispatch(ctx, db, greeting{Name: "rolled back"})
			return errBoom
		})
		greet.Dispatch(ctx, db, greeting{Name: "later"}, queue.Delay(time.Hour))
		other.Dispatch(ctx, db, greeting{Name: "unhandled"})

		var got recorder[string]
		w := newWorker(db, queue.Concurrency(2))
		queue.Handle(w, greet, func(_ context.Context, g greeting) error {
			got.add(g.Name)
			return nil
		})
		stop := start(t, w)
		eventually(t, "three greetings", func() bool { return len(got.list()) == 3 })
		stop()

		names := got.list()
		slices.Sort(names)
		if !slices.Equal(names, []string{"a", "b", "committed"}) {
			t.Fatalf("handled %v", names)
		}
		left := rows(t, db)
		if len(left) != 2 || left[0].Job != "test.greet" || left[1].Job != "test.other" || left[0].Status != "pending" || left[1].Status != "pending" {
			t.Fatalf("rows left = %+v; want the delayed and the unhandled job still pending", left)
		}
	})
}

func TestRetriesAndFailures(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		const backoff = 50 * time.Millisecond
		job := queue.MustJob[string]("test.flaky", queue.MaxAttempts(3), queue.Backoff(backoff))
		var mu sync.Mutex
		calls := map[string][]time.Time{}
		w := newWorker(db, queue.Concurrency(4))
		queue.Handle(w, job, func(_ context.Context, kind string) error {
			mu.Lock()
			calls[kind] = append(calls[kind], time.Now())
			n := len(calls[kind])
			mu.Unlock()
			switch kind {
			case "third time lucky":
				if n < 3 {
					return errBoom
				}
				return nil
			case "always fails":
				return errBoom
			case "permanent":
				return queue.Permanent(errors.New("user is gone"))
			case "panics":
				panic("handler bug")
			}
			return nil
		})
		for _, kind := range []string{"third time lucky", "always fails", "permanent", "panics"} {
			if err := job.Dispatch(ctx, db, kind); err != nil {
				t.Fatal(err)
			}
		}
		// A payload that does not decode into string can never succeed.
		queue.MustJob[int]("test.flaky").Dispatch(ctx, db, 42)

		stop := start(t, w)
		eventually(t, "four failed jobs", func() bool {
			failed, err := queue.Failed(ctx, db, 10)
			return err == nil && len(failed) == 4
		})
		eventually(t, "the lucky job to finish", func() bool { return len(rows(t, db)) == 4 })

		failed, err := queue.Failed(ctx, db, 10)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"decode payload": 1, "panic: handler bug": 3, "user is gone": 1, "boom": 3}
		var alwaysFails int64
		for i, f := range failed {
			if i > 0 && f.FailedAt.After(failed[i-1].FailedAt) {
				t.Errorf("failed[%d] failed at %s, after failed[%d]; want the most recent failure first", i, f.FailedAt, i-1)
			}
			if !f.ReservedUntil.IsZero() || f.FailedAt.IsZero() {
				t.Errorf("failed[%d] reserved until %s, failed at %s; want no reservation and a failure time", i, f.ReservedUntil, f.FailedAt)
			}
			matched := false
			for msg, attempts := range want {
				if strings.Contains(f.Error, msg) && f.Attempts == attempts {
					matched = true
					delete(want, msg)
				}
			}
			if !matched {
				t.Errorf("failed[%d] = attempts %d, error %q; not expected", i, f.Attempts, f.Error)
			}
			if f.Error == "boom" {
				alwaysFails = f.ID
			}
		}
		mu.Lock()
		lucky := calls["third time lucky"]
		mu.Unlock()
		if len(lucky) != 3 || lucky[1].Sub(lucky[0]) < backoff || lucky[2].Sub(lucky[1]) < 2*backoff {
			t.Fatalf("retries at %v; want 3 attempts spaced by %s, then %s", lucky, backoff, 2*backoff)
		}

		// Retry runs a failed job again with fresh attempts.
		if err := queue.Retry(ctx, db, alwaysFails); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the retried job to fail again", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(calls["always fails"]) == 6
		})
		stop()
		if err := queue.Retry(ctx, db, 999999); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Retry of a missing job = %v, want sql.ErrNoRows", err)
		}
	})
}

func TestHandlerSeesItsJob(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		job := queue.MustJob[string]("test.info", queue.MaxAttempts(2), queue.Backoff(time.Millisecond))
		var logs lockedBuffer
		w := queue.NewWorker(db, logging.New(&logs), queue.PollInterval(10*time.Millisecond))
		var mu sync.Mutex
		var seen []queue.RunningJob
		queue.Handle(w, job, func(ctx context.Context, _ string) error {
			j, ok := queue.JobFrom(ctx)
			if !ok {
				return queue.Permanent(errors.New("no job in ctx"))
			}
			mu.Lock()
			seen = append(seen, j)
			mu.Unlock()
			logging.New(&logs).InfoContext(ctx, "handled")
			if j.Attempt < j.MaxAttempts {
				return errBoom
			}
			return nil
		})
		if err := job.Dispatch(ctx, db, "x"); err != nil {
			t.Fatal(err)
		}
		stop := start(t, w)
		eventually(t, "the second attempt", func() bool { return len(rows(t, db)) == 0 })
		stop()
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != 2 || seen[0].Name != "test.info" || seen[0].ID == 0 || seen[0].Attempt != 1 || seen[1].Attempt != 2 || seen[1].MaxAttempts != 2 {
			t.Fatalf("handler saw %+v", seen)
		}
		if _, ok := queue.JobFrom(ctx); ok {
			t.Fatal("JobFrom reported a job outside a handler")
		}
		want := fmt.Sprintf("msg=handled job=test.info job_id=%d attempt=2", seen[0].ID)
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log =\n%s\nwant a record with %q", logs.String(), want)
		}
	})
}

func TestWithJobStandsInForTheWorker(t *testing.T) {
	want := queue.RunningJob{ID: 7, Name: "test.info", Attempt: 2, MaxAttempts: 3}
	ctx := queue.WithJob(t.Context(), want)
	if got, ok := queue.JobFrom(ctx); !ok || got != want {
		t.Fatalf("JobFrom = %+v, %v; want %+v", got, ok, want)
	}
	var logs lockedBuffer
	logging.New(&logs).InfoContext(ctx, "handled")
	if want := "msg=handled job=test.info job_id=7 attempt=2"; !strings.Contains(logs.String(), want) {
		t.Fatalf("log = %s; want a record with %q", logs.String(), want)
	}
}

// lockedBuffer collects log output from the worker's goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestShutdownReleasesRunningJob(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		job := queue.MustJob[int]("test.slow")
		started := make(chan struct{})
		var once sync.Once
		w := newWorker(db)
		queue.Handle(w, job, func(ctx context.Context, _ int) error {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return ctx.Err()
		})
		job.Dispatch(t.Context(), db, 1)
		stop := start(t, w)
		<-started
		stop()
		got := rows(t, db)
		if len(got) != 1 || got[0].Status != "pending" || got[0].Attempts != 0 || got[0].ReservedUntil != 0 {
			t.Fatalf("rows = %+v; an interrupted job goes back to pending without using an attempt", got)
		}
	})
}

func TestPermanentFailureDuringShutdownIsKept(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		job := queue.MustJob[int]("test.give_up")
		started := make(chan struct{})
		w := newWorker(db)
		queue.Handle(w, job, func(ctx context.Context, _ int) error {
			close(started)
			<-ctx.Done()
			return queue.Permanent(errors.New("gave up"))
		})
		job.Dispatch(t.Context(), db, 1)
		stop := start(t, w)
		<-started
		stop()
		if got := rows(t, db); len(got) != 1 || got[0].Status != "failed" || !strings.Contains(got[0].LastError, "gave up") {
			t.Fatalf("rows = %+v; a permanent failure stays failed even during shutdown", got)
		}
	})
}

// A handler that runs longer than the time allowed for recording its outcome still has it recorded.
func TestRecordsTheOutcomeOfLongJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := dbtest.Open(t, database.SQLite)
		m, err := migration.New(db, queue.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		job := queue.MustJob[string]("test.long", queue.Timeout(2*time.Minute))
		w := newWorker(db)
		queue.Handle(w, job, func(_ context.Context, kind string) error {
			time.Sleep(time.Minute)
			if kind == "fails" {
				return queue.Permanent(errBoom)
			}
			return nil
		})
		for _, kind := range []string{"succeeds", "fails"} {
			if err := job.Dispatch(t.Context(), db, kind); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Drain(t.Context(), 0); !errors.Is(err, errBoom) {
			t.Fatalf("Drain = %v, want the failed attempt's error", err)
		}
		if got := rows(t, db); len(got) != 1 || got[0].Status != "failed" || got[0].LastError != "boom" {
			t.Fatalf("rows = %+v; want the finished job deleted and the failed one recorded", got)
		}
	})
}

// A handler that ignores its canceled ctx runs past its reservation, which ends 1 minute after its timeout.
// Its own worker must not run the job again meanwhile, and once another worker has taken the job over, the first one's late result is not recorded.
func TestHandlersThatOutrunTheirReservation(t *testing.T) {
	migrated := func(t *testing.T) *database.DB {
		db := dbtest.Open(t, database.SQLite)
		m, err := migration.New(db, queue.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		return db
	}
	slow := func(context.Context, string) error {
		time.Sleep(75 * time.Second)
		return nil
	}
	t.Run("same worker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			db := migrated(t)
			job := queue.MustJob[string]("test.slow", queue.Timeout(5*time.Second))
			var logs lockedBuffer
			w := queue.NewWorker(db, logging.New(&logs), queue.Concurrency(2), queue.PollInterval(time.Second))
			var runs recorder[string]
			queue.Handle(w, job, func(ctx context.Context, p string) error {
				runs.add(p)
				return slow(ctx, p)
			})
			if err := job.Dispatch(t.Context(), db, "same"); err != nil {
				t.Fatal(err)
			}
			stop := start(t, w)
			time.Sleep(5 * time.Minute)
			stop()
			if got := runs.list(); !slices.Equal(got, []string{"same"}) {
				t.Errorf("runs = %q, want the job run once", got)
			}
			if got := rows(t, db); len(got) != 0 {
				t.Errorf("rows = %+v, want the finished job deleted", got)
			}
			if !strings.Contains(logs.String(), "returned after its reservation expired") {
				t.Errorf("log =\n%s\nwant a warning about the late handler", logs.String())
			}
		})
	})
	t.Run("another worker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			db := migrated(t)
			job := queue.MustJob[string]("test.slow", queue.Timeout(5*time.Second), queue.MaxAttempts(1))
			first, second := newWorker(db, queue.PollInterval(time.Second)), newWorker(db, queue.PollInterval(time.Second))
			queue.Handle(first, job, slow)
			queue.Handle(second, job, slow)
			if err := job.Dispatch(t.Context(), db, "another"); err != nil {
				t.Fatal(err)
			}
			stopFirst := start(t, first)
			time.Sleep(time.Second)
			stopSecond := start(t, second)
			time.Sleep(5 * time.Minute)
			stopSecond()
			stopFirst()
			// The second worker found the reservation expired with no attempt left and recorded the failure; the first one's late success must not delete that record.
			if got := rows(t, db); len(got) != 1 || got[0].Status != "failed" {
				t.Fatalf("rows = %+v, want the job failed as abandoned", got)
			}
		})
	})
}

// A job that runs out of time says so, instead of only "context deadline exceeded".
func TestTimeoutNamesItself(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		job := queue.MustJob[int]("test.timeout", queue.Timeout(50*time.Millisecond), queue.MaxAttempts(1))
		w := newWorker(db)
		queue.Handle(w, job, func(ctx context.Context, _ int) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if err := job.Dispatch(t.Context(), db, 1); err != nil {
			t.Fatal(err)
		}
		const want = "job timed out after 50ms: context deadline exceeded"
		if err := w.Drain(t.Context(), 0); err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Drain = %v, want %q", err, want)
		}
		if got := rows(t, db); len(got) != 1 || got[0].LastError != want {
			t.Fatalf("rows = %+v, want the timeout stored", got)
		}
	})
}

// A handler's error is stored even when the database could not take its text as it is.
func TestStoresErrorsEveryDatabaseCanHold(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		job := queue.MustJob[string]("test.bad_error", queue.MaxAttempts(2))
		w := newWorker(db)
		queue.Handle(w, job, func(_ context.Context, kind string) error {
			err := errors.New("nul \x00 bad \xff long " + strings.Repeat("é", 40000))
			if kind == "permanent" {
				return queue.Permanent(err)
			}
			return err
		})
		for _, kind := range []string{"retried", "permanent"} {
			if err := job.Dispatch(ctx, db, kind); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Drain(ctx, 0); err == nil {
			t.Fatal("Drain = nil, want the attempts' errors")
		}
		got := rows(t, db)
		if len(got) != 2 || got[0].Status != "pending" || got[0].Attempts != 1 || got[1].Status != "failed" {
			t.Fatalf("rows = %+v; want the first job waiting for its retry and the second failed", got)
		}
		for _, r := range got {
			if !strings.HasPrefix(r.LastError, "nul  bad \uFFFD long é") || len(r.LastError) > 1<<16-1 || !utf8.ValidString(r.LastError) {
				t.Errorf("job %d stored %d bytes starting %q; want valid UTF-8 without NUL, at most 65535 bytes", r.ID, len(r.LastError), r.LastError[:min(len(r.LastError), 20)])
			}
		}
	})
}

func TestReclaimsStaleJobsFirst(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		job := queue.MustJob[int]("test.order")
		job.Dispatch(ctx, db, 1)
		job.Dispatch(ctx, db, 2)
		// Job 2 belongs to a worker that died; job 1 is ready and older.
		expired := time.Now().Add(-time.Second).UnixMilli()
		if _, err := jobRows.Query(db).Where("id", 2).Update(ctx, map[string]any{"status": "running", "attempts": 1, "reserved_until": expired}); err != nil {
			t.Fatal(err)
		}
		var got recorder[int]
		w := newWorker(db)
		queue.Handle(w, job, func(_ context.Context, n int) error {
			got.add(n)
			return nil
		})
		stop := start(t, w)
		eventually(t, "both jobs to finish", func() bool { return len(rows(t, db)) == 0 })
		stop()
		if !slices.Equal(got.list(), []int{2, 1}) {
			t.Fatalf("handled %v, want the abandoned job first", got.list())
		}
	})
}

func TestReclaimsJobsAbandonedWhileRunning(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		job := queue.MustJob[int]("test.later")
		var got recorder[int]
		w := newWorker(db)
		queue.Handle(w, job, func(_ context.Context, n int) error {
			got.add(n)
			return nil
		})
		stop := start(t, w)
		defer stop()
		// A job another worker took and died with, after this worker last looked for such jobs.
		job.Dispatch(ctx, db, 7)
		eventually(t, "the job to run", func() bool { return len(got.list()) == 1 })
		// The delay keeps this worker from taking it as a pending job first.
		job.Dispatch(ctx, db, 8, queue.Delay(time.Hour))
		if n, err := jobRows.Query(db).Where("status", "pending").Update(ctx, map[string]any{"status": "running", "attempts": 1, "reserved_until": time.Now().Add(-time.Second).UnixMilli()}); err != nil || n != 1 {
			t.Fatalf("mark the job abandoned: %d rows, %v", n, err)
		}
		eventually(t, "the abandoned job to run", func() bool { return len(rows(t, db)) == 0 })
		if !slices.Equal(got.list(), []int{7, 8}) {
			t.Fatalf("handled %v", got.list())
		}
	})
}

func TestReclaimsJobsOfStoppedWorkers(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		job := queue.MustJob[int]("test.abandoned", queue.MaxAttempts(2))
		job.Dispatch(ctx, db, 1)
		job.Dispatch(ctx, db, 2)
		// Pretend a worker took both and died: job 1 has an attempt left, job 2 does not.
		expired := time.Now().Add(-time.Second).UnixMilli()
		for id, attempts := range map[int64]int{1: 1, 2: 2} {
			if _, err := jobRows.Query(db).Where("id", id).Update(ctx, map[string]any{"status": "running", "attempts": attempts, "reserved_until": expired}); err != nil {
				t.Fatal(err)
			}
		}
		var got recorder[int]
		w := newWorker(db)
		queue.Handle(w, job, func(_ context.Context, n int) error {
			got.add(n)
			return nil
		})
		stop := start(t, w)
		eventually(t, "the abandoned jobs to be settled", func() bool {
			left := rows(t, db)
			return len(left) == 1 && left[0].Status == "failed"
		})
		stop()
		if !slices.Equal(got.list(), []int{1}) {
			t.Fatalf("handled %v, want only the job with an attempt left", got.list())
		}
		if left := rows(t, db); !strings.Contains(left[0].LastError, "worker stopped") || left[0].Attempts != 2 || left[0].ReservedUntil != 0 {
			t.Fatalf("row = %+v", left[0])
		}
	})
}

func TestConcurrentWorkersRunEachJobOnce(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		job := queue.MustJob[int]("test.count")
		const total = 40
		for i := range total {
			if err := job.Dispatch(t.Context(), db, i); err != nil {
				t.Fatal(err)
			}
		}
		var got recorder[int]
		var stops []func()
		for range 2 {
			w := newWorker(db, queue.Concurrency(4))
			queue.Handle(w, job, func(_ context.Context, n int) error {
				got.add(n)
				return nil
			})
			stops = append(stops, start(t, w))
		}
		eventually(t, "every job", func() bool { return len(rows(t, db)) == 0 })
		for _, stop := range stops {
			stop()
		}
		seen := got.list()
		slices.Sort(seen)
		if len(seen) != total || len(slices.Compact(seen)) != total {
			t.Fatalf("handled %d jobs (%d distinct), want each of %d exactly once", len(got.list()), len(slices.Compact(seen)), total)
		}
	})
}

func TestStartReportsSetupErrors(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	ok := queue.MustJob[int]("test.ok")
	tests := []struct {
		name  string
		setup func() *queue.Worker
		want  string
	}{
		{"no jobs", func() *queue.Worker { return newWorker(db) }, "no jobs"},
		{"bad options", func() *queue.Worker {
			w := queue.NewWorker(db, discard, queue.Concurrency(0), queue.PollInterval(0))
			queue.Handle(w, ok, func(context.Context, int) error { return nil })
			return w
		}, "Concurrency must be at least 1"},
		{"nil handler", func() *queue.Worker {
			w := newWorker(db)
			queue.Handle(w, ok, nil)
			return w
		}, "nil handler"},
		{"twice", func() *queue.Worker {
			w := newWorker(db)
			queue.Handle(w, ok, func(context.Context, int) error { return nil })
			queue.Handle(w, ok, func(context.Context, int) error { return nil })
			return w
		}, "registered twice"},
		{"zero job", func() *queue.Worker {
			w := newWorker(db)
			queue.Handle(w, queue.Job[int]{}, func(context.Context, int) error { return nil })
			return w
		}, "not made by MustJob"},
		{"missing table", func() *queue.Worker {
			w := newWorker(db)
			queue.Handle(w, ok, func(context.Context, int) error { return nil })
			return w
		}, "apply the migration from queue.Migrations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.setup().Start(t.Context()); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Start = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestNewJobRejectsBadDefinitions(t *testing.T) {
	for name, make := range map[string]func(){
		"empty name":     func() { queue.MustJob[int]("") },
		"uppercase name": func() { queue.MustJob[int]("User.Send") },
		"empty part":     func() { queue.MustJob[int]("user..send") },
		"zero attempts":  func() { queue.MustJob[int]("a", queue.MaxAttempts(0)) },
		"zero backoff":   func() { queue.MustJob[int]("a", queue.Backoff(0)) },
		"zero timeout":   func() { queue.MustJob[int]("a", queue.Timeout(0)) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("MustJob should panic")
				}
			}()
			make()
		})
	}
}

func TestDispatchErrors(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	if err := queue.MustJob[int]("test.a").Dispatch(t.Context(), db, 1, queue.Delay(-time.Second)); err == nil {
		t.Fatal("a negative delay should be rejected")
	}
	if err := queue.MustJob[chan int]("test.b").Dispatch(t.Context(), db, make(chan int)); err == nil {
		t.Fatal("a payload that cannot be encoded should be rejected")
	}
	if err := queue.MustJob[int]("test.c").Dispatch(t.Context(), db, 1); err == nil || !strings.Contains(err.Error(), "queue: dispatch test.c") {
		t.Fatalf("dispatch without the jobs table = %v, want a dispatch error", err)
	}
	if !errors.Is(queue.Permanent(errBoom), errBoom) || queue.Permanent(nil) != nil {
		t.Fatal("Permanent must wrap its error and keep nil as nil")
	}
}

func TestDrain(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		greet := queue.MustJob[greeting]("test.greet")
		follow := queue.MustJob[greeting]("test.follow")
		flaky := queue.MustJob[greeting]("test.flaky", queue.Backoff(time.Minute))
		doomed := queue.MustJob[greeting]("test.doomed", queue.MaxAttempts(2), queue.Backoff(time.Minute))
		var got []string
		w := newWorker(db)
		queue.Handle(w, greet, func(ctx context.Context, g greeting) error {
			got = append(got, "greet "+g.Name)
			return follow.Dispatch(ctx, db, g)
		})
		queue.Handle(w, follow, func(_ context.Context, g greeting) error {
			got = append(got, "follow "+g.Name)
			return nil
		})
		failed := false
		queue.Handle(w, flaky, func(context.Context, greeting) error {
			if !failed {
				failed = true
				return errBoom
			}
			got = append(got, "flaky")
			return nil
		})
		queue.Handle(w, doomed, func(context.Context, greeting) error { return errBoom })
		pending := func(job queue.Job[greeting]) []greeting {
			t.Helper()
			list, err := job.Pending(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			return list
		}

		greet.Dispatch(ctx, db, greeting{Name: "now"})
		greet.Dispatch(ctx, db, greeting{Name: "later"}, queue.Delay(time.Hour))
		flaky.Dispatch(ctx, db, greeting{Name: "f"})
		// Ready jobs run, with the job a handler dispatched; the delayed job and the retry wait.
		if err := w.Drain(ctx, 0); !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "test.flaky 3, attempt 1") {
			t.Fatalf("Drain(0) = %v, want the flaky job's failure", err)
		}
		if !slices.Equal(got, []string{"greet now", "follow now"}) {
			t.Fatalf("after Drain(0) handled %q", got)
		}
		if p := pending(greet); !slices.Equal(p, []greeting{{Name: "later"}}) || !slices.Equal(pending(flaky), []greeting{{Name: "f"}}) || len(pending(follow)) != 0 {
			t.Fatalf("pending greet %v, flaky %v, follow %v; want the delayed greeting and the retry", p, pending(flaky), pending(follow))
		}
		// The retry's backoff ends within a minute; the delayed job's hour does not.
		if err := w.Drain(ctx, time.Minute); err != nil || !slices.Equal(got, []string{"greet now", "follow now", "flaky"}) {
			t.Fatalf("Drain(1m) = %v, handled %q; want the retry to succeed", err, got)
		}
		// A job whose retries all fall within the time uses up its attempts in one Drain.
		doomed.Dispatch(ctx, db, greeting{Name: "d"})
		err := w.Drain(ctx, 2*time.Hour)
		if !errors.Is(err, errBoom) || strings.Count(err.Error(), "test.doomed") != 2 {
			t.Fatalf("Drain(2h) = %v, want both attempts of the doomed job", err)
		}
		if !slices.Equal(got[3:], []string{"greet later", "follow later"}) {
			t.Fatalf("Drain(2h) handled %q, want the delayed greeting and its follow-up", got[3:])
		}
		if left := rows(t, db); len(left) != 1 || left[0].Job != "test.doomed" || left[0].Status != "failed" || left[0].Attempts != 2 || len(pending(doomed)) != 0 {
			t.Fatalf("rows left = %+v; want only the failed doomed job, which is not pending", left)
		}

		// A job a stopped worker left running is taken back once its reservation ends within the time.
		greet.Dispatch(ctx, db, greeting{Name: "abandoned"})
		if _, err := jobRows.Query(db).Where("status", "pending").Update(ctx, map[string]any{"status": "running", "attempts": 1, "reserved_until": time.Now().Add(2 * time.Minute).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		if err := w.Drain(ctx, 0); err != nil || len(got) != 5 {
			t.Fatalf("Drain(0) = %v, handled %q; want the reserved job left alone", err, got[5:])
		}
		if err := w.Drain(ctx, 3*time.Minute); err != nil || !slices.Equal(got[5:], []string{"greet abandoned", "follow abandoned"}) {
			t.Fatalf("Drain(3m) = %v, handled %q; want the abandoned job taken back", err, got[5:])
		}
	})
}

func TestStats(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		if got, err := queue.Stats(ctx, db); err != nil || len(got) != 0 {
			t.Fatalf("Stats of an empty queue = %v, %v", got, err)
		}
		b, a, c := queue.MustJob[int]("test.b"), queue.MustJob[int]("test.a"), queue.MustJob[int]("test.c")
		for _, d := range []struct {
			job   queue.Job[int]
			delay time.Duration
		}{{b, 0}, {b, 0}, {b, time.Hour}, {a, 0}, {c, time.Hour}} {
			if err := d.job.Dispatch(ctx, db, 0, queue.Delay(d.delay)); err != nil {
				t.Fatal(err)
			}
		}
		waited := time.Now().Add(-2 * time.Hour).UnixMilli()
		for id, set := range map[int64]map[string]any{1: {"status": "running"}, 2: {"available_at": waited}, 4: {"status": "failed"}} {
			if _, err := jobRows.Query(db).Where("id", id).Update(ctx, set); err != nil {
				t.Fatal(err)
			}
		}
		got, err := queue.Stats(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		// The delayed jobs count as pending without being ready.
		want := []queue.JobStats{{Job: "test.a", Failed: 1}, {Job: "test.b", Pending: 2, Running: 1, OldestReady: time.UnixMilli(waited)}, {Job: "test.c", Pending: 1}}
		if len(got) != len(want) {
			t.Fatalf("Stats = %+v, want %+v", got, want)
		}
		for i := range want {
			if g := got[i]; g.Job != want[i].Job || g.Pending != want[i].Pending || g.Running != want[i].Running || g.Failed != want[i].Failed || !g.OldestReady.Equal(want[i].OldestReady) {
				t.Errorf("Stats[%d] = %+v, want %+v", i, g, want[i])
			}
		}
	})
}

func TestDrainAndPendingErrors(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		if err := newWorker(db).Drain(ctx, 0); err == nil || !strings.Contains(err.Error(), "no jobs") {
			t.Fatalf("Drain without jobs = %v, want the setup error", err)
		}
		w := newWorker(db)
		queue.Handle(w, queue.MustJob[int]("test.ok"), func(context.Context, int) error { return nil })
		if err := w.Drain(ctx, -time.Second); err == nil {
			t.Fatal("Drain with a negative time should fail")
		}
		ordered := queue.MustJob[int]("test.ordered")
		for _, n := range []int{3, 1, 2} {
			if err := ordered.Dispatch(ctx, db, n); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := ordered.Pending(ctx, db); err != nil || !slices.Equal(got, []int{3, 1, 2}) {
			t.Fatalf("Pending = %v, %v; want the payloads in the order they were dispatched", got, err)
		}
		if err := queue.MustJob[greeting]("test.changed").Dispatch(ctx, db, greeting{Name: "a"}); err != nil {
			t.Fatal(err)
		}
		if _, err := queue.MustJob[int]("test.changed").Pending(ctx, db); err == nil || !strings.Contains(err.Error(), "decode payload") {
			t.Fatalf("Pending of a payload that no longer decodes = %v, want a decode error", err)
		}
	})
}
