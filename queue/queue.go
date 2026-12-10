// Package queue runs typed background jobs stored in the database, with retries and exponential backoff.
// Delivery is at least once: a job may run again after a crash or timeout, so handlers must be safe to repeat.
package queue

import (
	"context"
	"database/sql"
	"embed"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
)

// ModuleID is the migration module and the worker's module ID.
const ModuleID cluvarc.ModuleID = "framework.queue"

const (
	statusPending = "pending"
	statusRunning = "running"
	statusFailed  = "failed"
)

// record is a row of cluvarc_jobs; times are Unix milliseconds so every database compares them the same way.
type record struct {
	ID            int64  `db:"id,pk"`
	Job           string `db:"job"`
	Payload       string `db:"payload"`
	Status        string `db:"status"`
	Attempts      int    `db:"attempts"`
	AvailableAt   int64  `db:"available_at"`
	ReservedUntil int64  `db:"reserved_until"`
	LastError     string `db:"last_error"`
	FailedAt      int64  `db:"failed_at"`
	CreatedAt     int64  `db:"created_at"`
}

var jobs = database.MustTable[record]("cluvarc_jobs")

//go:embed migrations
var migrations embed.FS

// Migrations returns the migration that creates cluvarc_jobs for the dialect.
func Migrations(d *database.Dialect) migration.Source {
	return migration.Source{Module: ModuleID, FS: migrations, Dir: "migrations/" + d.Name()}
}

// Defaults for job options.
const (
	DefaultMaxAttempts = 3
	DefaultBackoff     = 10 * time.Second
	DefaultTimeout     = time.Minute
	maxBackoff         = time.Hour
)

type jobConfig struct {
	maxAttempts int
	backoff     time.Duration
	timeout     time.Duration
}

// JobOption configures a job.
type JobOption func(*jobConfig)

// MaxAttempts sets how many times the job runs before it is marked failed.
func MaxAttempts(n int) JobOption { return func(c *jobConfig) { c.maxAttempts = n } }

// Backoff sets the delay before the first retry; each later retry waits twice as long, up to one hour.
func Backoff(d time.Duration) JobOption { return func(c *jobConfig) { c.backoff = d } }

// Timeout sets how long one attempt may run before its context is canceled.
func Timeout(d time.Duration) JobOption { return func(c *jobConfig) { c.timeout = d } }

// Job is a typed job definition; its name is stored with every dispatched job, so keep it stable.
type Job[T any] struct {
	name string
	cfg  jobConfig
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// MustJob declares a job whose payload T is stored as JSON.
// The name uses lowercase letters, digits and underscores separated by dots, such as "user.send_welcome".
// It panics on an invalid name or option, since jobs are declared once at package level.
func MustJob[T any](name string, opts ...JobOption) Job[T] {
	cfg := jobConfig{maxAttempts: DefaultMaxAttempts, backoff: DefaultBackoff, timeout: DefaultTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	switch {
	case len(name) > 255 || !namePattern.MatchString(name):
		panic(fmt.Sprintf("queue: invalid job name %q", name))
	case cfg.maxAttempts < 1:
		panic(fmt.Sprintf("queue: job %s: MaxAttempts must be at least 1", name))
	case cfg.backoff <= 0 || cfg.timeout <= 0:
		panic(fmt.Sprintf("queue: job %s: Backoff and Timeout must be positive", name))
	}
	return Job[T]{name: name, cfg: cfg}
}

// Name returns the job name.
func (j Job[T]) Name() string { return j.name }

// DispatchOption configures one dispatch.
type DispatchOption func(*dispatchConfig)

type dispatchConfig struct {
	delay time.Duration
}

// Delay makes the job available only after d.
func Delay(d time.Duration) DispatchOption { return func(c *dispatchConfig) { c.delay = d } }

// Dispatch stores a job for the workers; with a ctx that carries a transaction of q, the job is enqueued only if the transaction commits.
func (j Job[T]) Dispatch(ctx context.Context, q database.Executor, payload T, opts ...DispatchOption) error {
	var cfg dispatchConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.delay < 0 {
		return fmt.Errorf("queue: dispatch %s: negative delay %s", j.name, cfg.delay)
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("queue: dispatch %s: encode payload: %w", j.name, err)
	}
	now := time.Now().UnixMilli()
	r := record{Job: j.name, Payload: string(b), Status: statusPending, AvailableAt: now + cfg.delay.Milliseconds(), CreatedAt: now}
	if err := jobs.Insert(ctx, q, &r); err != nil {
		return fmt.Errorf("queue: dispatch %s: %w", j.name, err)
	}
	return nil
}

// Pending returns the payloads of this job's jobs that have not run yet or wait for a retry, in the order they were dispatched.
// Tests use it to check what a request or handler dispatched; it reads every such job, so keep it to tests.
func (j Job[T]) Pending(ctx context.Context, q database.Executor) ([]T, error) {
	rows, err := jobs.Query(q).Where("job", j.name).Where("status", statusPending).OrderBy("id", database.Asc).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("queue: pending %s: %w", j.name, err)
	}
	out := make([]T, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal([]byte(r.Payload), &out[i]); err != nil {
			return nil, fmt.Errorf("queue: pending %s: job %d: decode payload: %w", j.name, r.ID, err)
		}
	}
	return out, nil
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks err as not worth retrying, so the job is marked failed at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// StoredJob is a job as the queue stores it, for commands that inspect the queue.
type StoredJob struct {
	ID            int64
	Job           string
	Status        string // pending, running or failed
	Payload       string
	Attempts      int
	Error         string // the error of the last failed attempt
	CreatedAt     time.Time
	AvailableAt   time.Time
	ReservedUntil time.Time // zero unless running
	FailedAt      time.Time // zero unless failed
}

func stored(r record) StoredJob {
	at := func(ms int64) time.Time {
		if ms == 0 {
			return time.Time{}
		}
		return time.UnixMilli(ms)
	}
	return StoredJob{ID: r.ID, Job: r.Job, Status: r.Status, Payload: r.Payload, Attempts: r.Attempts, Error: r.LastError,
		CreatedAt: at(r.CreatedAt), AvailableAt: at(r.AvailableAt), ReservedUntil: at(r.ReservedUntil), FailedAt: at(r.FailedAt)}
}

func list(ctx context.Context, q database.Query[record]) ([]StoredJob, error) {
	rows, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("queue: %w", err)
	}
	out := make([]StoredJob, len(rows))
	for i, r := range rows {
		out[i] = stored(r)
	}
	return out, nil
}

// Failed lists up to limit jobs that used up their attempts or failed permanently, the most recent failure first.
func Failed(ctx context.Context, q database.Executor, limit int) ([]StoredJob, error) {
	return list(ctx, jobs.Query(q).Where("status", statusFailed).OrderBy("failed_at", database.Desc).OrderBy("id", database.Desc).Limit(limit))
}

// Queued lists up to limit jobs that are pending or running, in the order they become available.
// A job that stays pending long after it became available may have a name that no worker handles.
func Queued(ctx context.Context, q database.Executor, limit int) ([]StoredJob, error) {
	return list(ctx, jobs.Query(q).WhereIn("status", statusPending, statusRunning).
		OrderBy("available_at", database.Asc).OrderBy("id", database.Asc).Limit(limit))
}

// JobStats counts the stored jobs of one name by status.
type JobStats struct {
	Job     string
	Pending int64 // ready, or waiting for a delay or a retry
	Running int64
	Failed  int64
	// OldestReady is when the pending job that has waited longest became ready, or zero if no pending job is ready.
	// A time long past means no worker keeps up with the job, or none handles its name, such as after it was renamed.
	OldestReady time.Time
}

// Stats counts the stored jobs by name and status, sorted by name.
func Stats(ctx context.Context, q database.Executor) ([]JobStats, error) {
	rows, err := q.QueryContext(ctx, `SELECT job, status, COUNT(*), MIN(CASE WHEN available_at <= `+q.Dialect().Placeholder(1)+` THEN available_at END)
		FROM cluvarc_jobs GROUP BY job, status ORDER BY job`, time.Now().UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("queue: stats: %w", err)
	}
	defer rows.Close()
	var out []JobStats
	for rows.Next() {
		var job, status string
		var n int64
		var ready sql.NullInt64
		if err := rows.Scan(&job, &status, &n, &ready); err != nil {
			return nil, fmt.Errorf("queue: stats: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].Job != job {
			out = append(out, JobStats{Job: job})
		}
		s := &out[len(out)-1]
		switch status {
		case statusPending:
			s.Pending = n
			if ready.Valid {
				s.OldestReady = time.UnixMilli(ready.Int64)
			}
		case statusRunning:
			s.Running = n
		case statusFailed:
			s.Failed = n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("queue: stats: %w", err)
	}
	return out, nil
}

// Get returns one job, or an error matching sql.ErrNoRows.
func Get(ctx context.Context, q database.Executor, id int64) (StoredJob, error) {
	r, err := jobs.Find(ctx, q, id)
	if err != nil {
		return StoredJob{}, fmt.Errorf("queue: job %d: %w", id, err)
	}
	return stored(r), nil
}

// Forget deletes a failed or pending job, such as one whose name no worker handles, or returns an error matching sql.ErrNoRows.
// A running job is not deleted, since its worker would record its outcome.
func Forget(ctx context.Context, q database.Executor, id int64) error {
	n, err := jobs.Query(q).Where("id", id).WhereIn("status", statusFailed, statusPending).Delete(ctx)
	if err != nil {
		return fmt.Errorf("queue: forget %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("queue: forget %d: no failed or pending job with this id: %w", id, sql.ErrNoRows)
	}
	return nil
}

// Flush deletes every failed job and returns how many it deleted.
func Flush(ctx context.Context, q database.Executor) (int64, error) {
	n, err := jobs.Query(q).Where("status", statusFailed).Delete(ctx)
	if err != nil {
		return 0, fmt.Errorf("queue: flush: %w", err)
	}
	return n, nil
}

// Retry makes a failed job run again with a fresh set of attempts, or returns an error matching sql.ErrNoRows.
func Retry(ctx context.Context, q database.Executor, id int64) error {
	n, err := jobs.Query(q).Where("id", id).Where("status", statusFailed).Update(ctx, map[string]any{
		"status": statusPending, "attempts": 0, "available_at": time.Now().UnixMilli(), "reserved_until": 0, "last_error": "", "failed_at": 0,
	})
	if err != nil {
		return fmt.Errorf("queue: retry %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("queue: retry %d: no failed job with this id: %w", id, sql.ErrNoRows)
	}
	return nil
}

// errNoHandlers is returned by Start when nothing was registered with Handle.
var errNoHandlers = errors.New("queue: worker has no jobs; register them with queue.Handle")
