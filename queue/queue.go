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

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/migration"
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

// Dispatch stores a job for the workers; pass a transaction to enqueue it only if the transaction commits.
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

// FailedJob is a job that used up its attempts or failed permanently.
type FailedJob struct {
	ID       int64
	Job      string
	Payload  string
	Attempts int
	Error    string
	FailedAt time.Time
}

// Failed lists up to limit failed jobs, newest first.
func Failed(ctx context.Context, q database.Executor, limit int) ([]FailedJob, error) {
	rows, err := jobs.Query(q).Where("status", statusFailed).OrderBy("id", database.Desc).Limit(limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("queue: %w", err)
	}
	out := make([]FailedJob, len(rows))
	for i, r := range rows {
		out[i] = FailedJob{ID: r.ID, Job: r.Job, Payload: r.Payload, Attempts: r.Attempts, Error: r.LastError, FailedAt: time.UnixMilli(r.FailedAt)}
	}
	return out, nil
}

// Retry makes a failed job run again with a fresh set of attempts, or returns an error matching sql.ErrNoRows.
func Retry(ctx context.Context, q database.Executor, id int64) error {
	n, err := jobs.Query(q).Where("id", id).Where("status", statusFailed).Update(ctx, map[string]any{
		"status": statusPending, "attempts": 0, "available_at": time.Now().UnixMilli(), "last_error": "", "failed_at": 0,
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
