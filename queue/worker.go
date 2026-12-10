package queue

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/logging"
)

// reservationGrace is how long past its timeout a running job stays reserved before another worker may take it over.
const reservationGrace = time.Minute

// claimBatch is how many candidate jobs one claim looks at.
const claimBatch = 10

// staleEvery is how often a worker looks for jobs that a stopped worker left running.
// Such jobs are rare and wait out their reservation first, while the search reads the index entries of every finished job until vacuum removes them.
const staleEvery = time.Second

// Worker runs the jobs registered with Handle; it is a module whose Run processes jobs until ctx is canceled.
type Worker struct {
	db          *database.DB
	log         *slog.Logger
	concurrency int
	poll        time.Duration
	handlers    map[string]handler
	errs        []error
	lastStale   int64 // when Run last looked for abandoned jobs, in Unix milliseconds; only Run's goroutine uses it
}

type handler struct {
	cfg jobConfig
	run func(ctx context.Context, payload []byte) error
}

// WorkerOption configures a Worker.
type WorkerOption func(*Worker)

// Concurrency sets how many jobs run at the same time, 1 by default.
func Concurrency(n int) WorkerOption { return func(w *Worker) { w.concurrency = n } }

// PollInterval sets how long the worker waits before looking again when no job is ready, 1 second by default.
func PollInterval(d time.Duration) WorkerOption { return func(w *Worker) { w.poll = d } }

// NewWorker creates a worker on db; log receives job failures.
// Option errors are reported by Start.
func NewWorker(db *database.DB, log *slog.Logger, opts ...WorkerOption) *Worker {
	if db == nil || log == nil {
		panic("queue: NewWorker requires a database and a logger")
	}
	w := &Worker{db: db, log: log, concurrency: 1, poll: time.Second, handlers: make(map[string]handler)}
	for _, opt := range opts {
		opt(w)
	}
	if w.concurrency < 1 {
		w.errs = append(w.errs, fmt.Errorf("queue: Concurrency must be at least 1, got %d", w.concurrency))
	}
	if w.poll <= 0 {
		w.errs = append(w.errs, fmt.Errorf("queue: PollInterval must be positive, got %s", w.poll))
	}
	return w
}

// Handle registers fn to run job; call it before the app runs.
// Registration errors are reported by Start.
func Handle[T any](w *Worker, job Job[T], fn func(ctx context.Context, payload T) error) {
	switch {
	case job.name == "":
		w.errs = append(w.errs, errors.New("queue: Handle with a job not made by MustJob"))
		return
	case fn == nil:
		w.errs = append(w.errs, fmt.Errorf("queue: Handle %s: nil handler", job.name))
		return
	}
	if _, dup := w.handlers[job.name]; dup {
		w.errs = append(w.errs, fmt.Errorf("queue: Handle %s: registered twice", job.name))
		return
	}
	w.handlers[job.name] = handler{cfg: job.cfg, run: func(ctx context.Context, payload []byte) error {
		var v T
		if err := json.Unmarshal(payload, &v); err != nil {
			return Permanent(fmt.Errorf("decode payload: %w", err))
		}
		return fn(ctx, v)
	}}
}

// ID returns ModuleID, so an App can register only one Worker.
func (w *Worker) ID() cluvarc.ModuleID { return ModuleID }

// Start reports configuration and registration errors, and a missing jobs table, before any job runs.
func (w *Worker) Start(ctx context.Context) error {
	if len(w.errs) > 0 {
		return errors.Join(w.errs...)
	}
	if len(w.handlers) == 0 {
		return errNoHandlers
	}
	if _, err := jobs.Query(w.db).Limit(1).All(ctx); err != nil {
		return fmt.Errorf("queue: read the jobs table: %w (apply the migration from queue.Migrations)", err)
	}
	return nil
}

// Stop has nothing to release; Run has already returned when it is called.
func (w *Worker) Stop(context.Context) error { return nil }

// Run claims and runs jobs until ctx is canceled, then cancels the running jobs and waits for them to return.
func (w *Worker) Run(ctx context.Context) error {
	names := w.jobNames()
	slots := make(chan struct{}, w.concurrency)
	var running sync.WaitGroup
	var mu sync.Mutex
	busy := make(map[int64]bool)
	w.log.InfoContext(ctx, "queue: worker started", "jobs", names, "concurrency", w.concurrency)
	defer func() {
		mu.Lock()
		ids := slices.Sorted(maps.Keys(busy))
		mu.Unlock()
		// A job that ignores its canceled ctx keeps the process from stopping; its ID tells which one.
		w.log.InfoContext(ctx, "queue: worker stopping", "running", ids)
		running.Wait()
		w.log.InfoContext(ctx, "queue: worker stopped")
	}()
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		now := time.Now().UnixMilli()
		stale := now-w.lastStale >= staleEvery.Milliseconds()
		if stale {
			w.lastStale = now
		}
		mu.Lock()
		held := slices.Collect(maps.Keys(busy))
		mu.Unlock()
		r, ok, err := w.claim(ctx, names, now, stale, held)
		if !ok {
			<-slots
			if err != nil && ctx.Err() == nil {
				w.log.ErrorContext(ctx, "queue: claim jobs", "error", err)
			}
			if !sleep(ctx, w.poll) {
				return nil
			}
			continue
		}
		mu.Lock()
		busy[r.ID] = true
		mu.Unlock()
		running.Go(func() {
			defer func() {
				mu.Lock()
				delete(busy, r.ID)
				mu.Unlock()
				<-slots
			}()
			w.process(ctx, r)
		})
	}
}

// Drain runs due jobs one at a time in the caller's goroutine until none is left, for tests; it returns the errors of the attempts that failed, joined.
// A job is due when it is ready, or becomes ready within the given time through Delay or a retry's backoff.
// So Drain(ctx, 0) runs what is ready, and Drain(ctx, time.Hour) also runs what the next hour would, retries included, without waiting.
// Jobs that the handlers dispatch are due too; a handler that always dispatches a ready job keeps Drain running.
// Drain a worker whose Run is not running, or Run may take the jobs instead.
func (w *Worker) Drain(ctx context.Context, within time.Duration) error {
	if within < 0 {
		return fmt.Errorf("queue: Drain within %s: must not be negative", within)
	}
	if err := w.Start(ctx); err != nil {
		return err
	}
	names := w.jobNames()
	var errs []error
	for {
		r, ok, err := w.claim(ctx, names, time.Now().Add(within).UnixMilli(), true, nil)
		if err != nil || !ok {
			return errors.Join(append(errs, err)...)
		}
		if err := w.process(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("queue: job %s %d, attempt %d: %w", r.Job, r.ID, r.Attempts, err))
		}
	}
}

func (w *Worker) jobNames() []any {
	names := make([]any, 0, len(w.handlers))
	for _, name := range slices.Sorted(maps.Keys(w.handlers)) {
		names = append(names, name)
	}
	return names
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// claim reserves a job that is ready by due, in Unix milliseconds; with stale, it first looks for a running job whose reservation expired by then because its worker stopped.
// held are the jobs this worker still runs: their handlers outran the reservation, and taking them again would run them twice at once.
// The conditional UPDATE only succeeds for one worker, so the same job is never claimed twice.
// MySQL counts changed rows rather than matched rows; each conditional UPDATE here changes status or attempts, so the count stays correct.
func (w *Worker) claim(ctx context.Context, names []any, due int64, stale bool, held []int64) (record, bool, error) {
	q := jobs.Query(w.db).WhereIn("job", names...).OrderBy("id", database.Asc).Limit(claimBatch)
	ready, err := q.Where("status", statusPending).WhereOp("available_at", database.Le, due).All(ctx)
	if err != nil {
		return record{}, false, err
	}
	var abandoned []record
	if stale {
		sq := q.Where("status", statusRunning).WhereOp("reserved_until", database.Le, due)
		for _, id := range held {
			sq = sq.WhereOp("id", database.Ne, id)
		}
		if abandoned, err = sq.All(ctx); err != nil {
			return record{}, false, err
		}
	}
	// Abandoned jobs go first; otherwise a busy queue would keep them waiting forever.
	for _, r := range append(abandoned, ready...) {
		h := w.handlers[r.Job]
		until := time.Now().Add(h.cfg.timeout + reservationGrace).UnixMilli()
		n, err := jobs.Query(w.db).Where("id", r.ID).Where("status", r.Status).Where("attempts", r.Attempts).
			Update(ctx, map[string]any{"status": statusRunning, "attempts": r.Attempts + 1, "reserved_until": until})
		if err != nil {
			return record{}, false, err
		}
		if n == 1 {
			r.Status, r.Attempts, r.ReservedUntil = statusRunning, r.Attempts+1, until
			return r, true, nil
		}
	}
	return record{}, false, nil
}

// RunningJob describes the job that a handler runs.
type RunningJob struct {
	ID          int64
	Name        string
	Attempt     int // 1 on the first run
	MaxAttempts int
}

type runningKey struct{}

// JobFrom returns the job that a handler's ctx belongs to; ok is false outside a job handler.
// Records logged with that ctx carry the job's name, ID and attempt too.
func JobFrom(ctx context.Context) (RunningJob, bool) {
	j, ok := ctx.Value(runningKey{}).(RunningJob)
	return j, ok
}

// WithJob returns a copy of ctx that carries job, as the ctx that the worker gives a handler does, so a handler can be tested without a worker.
// JobFrom then returns job, and records logged with the ctx carry its name, ID and attempt.
func WithJob(ctx context.Context, job RunningJob) context.Context {
	ctx = context.WithValue(ctx, runningKey{}, job)
	return logging.With(ctx, slog.String("job", job.Name), slog.Int64("job_id", job.ID), slog.Int("attempt", job.Attempt))
}

// process runs one claimed job, records the outcome and returns the attempt's error.
func (w *Worker) process(ctx context.Context, r record) error {
	h := w.handlers[r.Job]
	log := w.log.With("job", r.Job, "job_id", r.ID, "attempt", r.Attempts)
	if r.Attempts > h.cfg.maxAttempts {
		log.ErrorContext(ctx, "queue: job abandoned by a stopped worker")
		bg, cancel := recording(ctx)
		defer cancel()
		w.finish(bg, log, r, map[string]any{"status": statusFailed, "attempts": h.cfg.maxAttempts, "reserved_until": 0,
			"last_error": errAbandoned.Error(), "failed_at": time.Now().UnixMilli()})
		return errAbandoned
	}
	runCtx, cancelRun := context.WithTimeout(ctx, h.cfg.timeout)
	runCtx = WithJob(runCtx, RunningJob{ID: r.ID, Name: r.Job, Attempt: r.Attempts, MaxAttempts: h.cfg.maxAttempts})
	err := runHandler(runCtx, h, r.Payload)
	if err != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("job timed out after %s: %w", h.cfg.timeout, err)
	}
	cancelRun()
	if time.Now().UnixMilli() > r.ReservedUntil {
		log.WarnContext(ctx, "queue: job handler returned after its reservation expired, so another worker may have run the job too; handlers must return when ctx is done", "timeout", h.cfg.timeout)
	}
	// The time to record the outcome starts only now, however long the handler ran.
	bg, cancel := recording(ctx)
	defer cancel()
	now := time.Now()
	var permanent permanentError
	isPermanent := errors.As(err, &permanent)
	switch {
	case err == nil:
		n, err := jobs.Query(w.db).Where("id", r.ID).Where("status", statusRunning).Where("attempts", r.Attempts).Delete(bg)
		if err != nil || n == 0 {
			log.ErrorContext(ctx, "queue: remove finished job", "error", err, "removed", n)
		}
	case ctx.Err() != nil && !isPermanent:
		log.InfoContext(ctx, "queue: job interrupted by shutdown; it will run again", "error", err)
		w.finish(bg, log, r, map[string]any{"status": statusPending, "attempts": r.Attempts - 1,
			"available_at": now.UnixMilli(), "reserved_until": 0})
	case isPermanent || r.Attempts >= h.cfg.maxAttempts:
		log.ErrorContext(ctx, "queue: job failed", "error", err)
		w.finish(bg, log, r, map[string]any{"status": statusFailed, "reserved_until": 0, "last_error": storable(err.Error()), "failed_at": now.UnixMilli()})
	default:
		delay := backoff(h.cfg.backoff, r.Attempts)
		log.WarnContext(ctx, "queue: job failed; retrying", "error", err, "retry_in", delay)
		w.finish(bg, log, r, map[string]any{"status": statusPending, "available_at": now.Add(delay).UnixMilli(),
			"reserved_until": 0, "last_error": storable(err.Error())})
	}
	return err
}

// recording returns a context for recording a job's outcome, which must happen even while the worker shuts down.
func recording(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

// maxErrorBytes is the most of an error that is stored, as much as MySQL's TEXT column holds.
const maxErrorBytes = 1<<16 - 1

// storable makes an error's text one that every database can store: valid UTF-8 without NUL bytes, cut to maxErrorBytes.
func storable(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if len(s) > maxErrorBytes {
		// Cutting may split a character; ToValidUTF8 drops its remaining bytes.
		s = strings.ToValidUTF8(s[:maxErrorBytes], "")
	}
	return s
}

var errAbandoned = errors.New("worker stopped before the job finished")

// finish updates the job only if this worker still holds it.
func (w *Worker) finish(ctx context.Context, log *slog.Logger, r record, set map[string]any) {
	n, err := jobs.Query(w.db).Where("id", r.ID).Where("status", statusRunning).Where("attempts", r.Attempts).Update(ctx, set)
	if err != nil || n == 0 {
		log.ErrorContext(ctx, "queue: record job outcome; the job will run again after its reservation expires", "error", err, "updated", n)
	}
}

func runHandler(ctx context.Context, h handler, payload string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return h.run(ctx, []byte(payload))
}

// backoff doubles base for each earlier attempt, up to maxBackoff.
func backoff(base time.Duration, attempt int) time.Duration {
	d := base
	for range attempt - 1 {
		if d >= maxBackoff/2 {
			return maxBackoff
		}
		d *= 2
	}
	return min(d, maxBackoff)
}
