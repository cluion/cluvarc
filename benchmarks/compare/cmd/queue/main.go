// Command queue measures the Cluvarc queue on a real database: how fast jobs are dispatched,
// how many jobs per second workers finish, and the time from dispatch to the start of a job.
//
// Drain mode dispatches every job first and then measures the workers alone:
//
//	go run ./cmd/queue -db postgres -dsn "$DSN" -jobs 20000 -workers 4 -concurrency 8
//
// Steady mode dispatches at a fixed rate while the workers run, which shows latency below capacity:
//
//	go run ./cmd/queue -db postgres -dsn "$DSN" -rate 500 -duration 30s -workers 2 -concurrency 8
//
// Every worker runs in this process with its own polling loop, as separate worker processes would.
// It clears the queue table first, so point it at a database used only for this.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/queue"
)

type payload struct {
	Seq int64 `json:"seq"`
	At  int64 `json:"at"`
}

var job = queue.MustJob[payload]("bench.noop", queue.MaxAttempts(1))

type options struct {
	db, dsn               string
	jobs, workers, conc   int
	dispatchers, maxConns int
	rate                  int
	duration, work, poll  time.Duration
}

func main() {
	var o options
	flag.StringVar(&o.db, "db", "postgres", "postgres, mysql or sqlite")
	flag.StringVar(&o.dsn, "dsn", "", "data source name; a temporary file for sqlite when empty")
	flag.IntVar(&o.jobs, "jobs", 10000, "jobs to dispatch in drain mode")
	flag.IntVar(&o.workers, "workers", 1, "workers, each with its own polling loop")
	flag.IntVar(&o.conc, "concurrency", 1, "jobs each worker runs at once")
	flag.IntVar(&o.dispatchers, "dispatchers", 8, "goroutines dispatching jobs")
	flag.IntVar(&o.maxConns, "max-conns", 32, "maximum open database connections")
	flag.IntVar(&o.rate, "rate", 0, "jobs per second to dispatch in steady mode; 0 selects drain mode")
	flag.DurationVar(&o.duration, "duration", 30*time.Second, "how long steady mode dispatches")
	flag.DurationVar(&o.work, "work", 0, "time each job sleeps")
	flag.DurationVar(&o.poll, "poll", 50*time.Millisecond, "worker poll interval when the queue is empty")
	flag.Parse()
	if err := run(o); err != nil {
		log.Fatal(err)
	}
}

func run(o options) error {
	db, err := open(o)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	m, err := migration.New(db, queue.Migrations(db.Dialect()))
	if err != nil {
		return err
	}
	if _, err := m.Up(ctx); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM cluvarc_jobs"); err != nil {
		return err
	}

	r := &recorder{seen: make(map[int64]bool)}
	logs := &counter{}
	logger := slog.New(logs)
	if o.rate > 0 {
		return steady(ctx, o, db, r, logger, logs)
	}
	return drain(ctx, o, db, r, logger, logs)
}

func open(o options) (*database.DB, error) {
	var driver string
	var dialect *database.Dialect
	switch o.db {
	case "postgres":
		driver, dialect = "pgx", database.Postgres
	case "mysql":
		driver, dialect = "mysql", database.MySQL
	case "sqlite":
		driver, dialect = "sqlite", database.SQLite
	default:
		return nil, fmt.Errorf("unknown -db %q", o.db)
	}
	dsn := o.dsn
	if dsn == "" && o.db == "sqlite" {
		dir, err := os.MkdirTemp("", "cluvarc-queue-")
		if err != nil {
			return nil, err
		}
		dsn = "file:" + filepath.Join(dir, "queue.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	}
	if dsn == "" {
		return nil, errors.New("-dsn is required")
	}
	sqlDB, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(o.maxConns)
	sqlDB.SetMaxIdleConns(o.maxConns)
	return database.New(sqlDB, dialect), nil
}

func drain(ctx context.Context, o options, db *database.DB, r *recorder, logger *slog.Logger, logs *counter) error {
	begin := time.Now()
	if err := dispatch(ctx, db, o.dispatchers, int64(o.jobs), nil); err != nil {
		return err
	}
	took := time.Since(begin)
	fmt.Printf("dispatch: %d jobs in %s, %.0f jobs/s with %d goroutines\n", o.jobs, took.Round(time.Millisecond), float64(o.jobs)/took.Seconds(), o.dispatchers)

	r.reset(time.Now())
	stop := startWorkers(ctx, o, db, r, logger)
	for r.done.Load() < int64(o.jobs) && logs.errors.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(r.begin)
	stop()
	fmt.Printf("process: %d jobs in %s, %.0f jobs/s with %d workers × %d\n", r.done.Load(), elapsed.Round(time.Millisecond), float64(r.done.Load())/elapsed.Seconds(), o.workers, o.conc)
	return r.check(int64(o.jobs), logs)
}

func steady(ctx context.Context, o options, db *database.DB, r *recorder, logger *slog.Logger, logs *counter) error {
	r.reset(time.Now())
	stop := startWorkers(ctx, o, db, r, logger)
	total := int64(o.rate) * int64(o.duration/time.Second)
	tick := time.NewTicker(time.Second / time.Duration(o.rate))
	if err := dispatch(ctx, db, o.dispatchers, total, tick.C); err != nil {
		tick.Stop()
		stop()
		return err
	}
	tick.Stop()
	deadline := time.Now().Add(30 * time.Second)
	for r.done.Load() < total && time.Now().Before(deadline) && logs.errors.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	lat := r.latencies()
	fmt.Printf("steady: %d jobs at %d/s with %d workers × %d; dispatch to start p50 %s, p95 %s, p99 %s, max %s\n",
		r.done.Load(), o.rate, o.workers, o.conc, pct(lat, 50), pct(lat, 95), pct(lat, 99), pct(lat, 100))
	return r.check(total, logs)
}

// dispatch stores n jobs from several goroutines; with tick, each job waits for the next tick first.
func dispatch(ctx context.Context, db *database.DB, goroutines int, n int64, tick <-chan time.Time) error {
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make([]error, goroutines)
	for g := range goroutines {
		wg.Go(func() {
			for {
				seq := next.Add(1)
				if seq > n {
					return
				}
				if tick != nil {
					<-tick
				}
				if err := job.Dispatch(ctx, db, payload{Seq: seq, At: time.Now().UnixNano()}); err != nil {
					errs[g] = err
					return
				}
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func startWorkers(ctx context.Context, o options, db *database.DB, r *recorder, logger *slog.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for range o.workers {
		w := queue.NewWorker(db, logger, queue.Concurrency(o.conc), queue.PollInterval(o.poll))
		queue.Handle(w, job, func(ctx context.Context, p payload) error {
			r.record(p, time.Now())
			if o.work > 0 {
				time.Sleep(o.work)
			}
			return nil
		})
		if err := w.Start(ctx); err != nil {
			log.Fatal(err)
		}
		wg.Go(func() {
			if err := w.Run(ctx); err != nil {
				log.Print(err)
			}
		})
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

// recorder counts started jobs, notes any job that starts twice, and keeps the dispatch-to-start latencies.
type recorder struct {
	mu    sync.Mutex
	seen  map[int64]bool
	lat   []time.Duration
	dups  int
	done  atomic.Int64
	begin time.Time
}

func (r *recorder) reset(t time.Time) { r.begin = t }

func (r *recorder) record(p payload, now time.Time) {
	r.mu.Lock()
	if r.seen[p.Seq] {
		r.dups++
	}
	r.seen[p.Seq] = true
	r.lat = append(r.lat, now.Sub(time.Unix(0, p.At)))
	r.mu.Unlock()
	r.done.Add(1)
}

func (r *recorder) latencies() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(slices.Values(r.lat))
}

func (r *recorder) check(want int64, logs *counter) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Printf("check: %d of %d jobs started, %d started twice, %d warnings, %d errors logged\n", len(r.seen), want, r.dups, logs.warnings.Load(), logs.errors.Load())
	if int64(len(r.seen)) != want || r.dups > 0 || logs.errors.Load() > 0 {
		return fmt.Errorf("queue check failed; last error: %s", logs.last())
	}
	return nil
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, len(sorted)*p/100)].Round(time.Microsecond)
}

// counter is a slog.Handler that counts the worker's warnings and errors and keeps the last error message.
type counter struct {
	warnings, errors atomic.Int64
	mu               sync.Mutex
	lastErr          string
}

func (c *counter) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (c *counter) Handle(_ context.Context, rec slog.Record) error {
	if rec.Level < slog.LevelError {
		c.warnings.Add(1)
		return nil
	}
	c.errors.Add(1)
	msg := rec.Message
	rec.Attrs(func(a slog.Attr) bool {
		msg += " " + a.String()
		return true
	})
	c.mu.Lock()
	c.lastErr = msg
	c.mu.Unlock()
	return nil
}

func (c *counter) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

func (c *counter) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *counter) WithGroup(string) slog.Handler      { return c }
