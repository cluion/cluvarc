// Package scheduler runs tasks on cron expressions, daily times or fixed intervals.
// Several processes with the same tasks each run them, unless Shared lets them share the tasks through the database.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/logging"
)

// Scheduler is a module whose Run starts each task at its scheduled times until ctx is canceled.
type Scheduler struct {
	log   *slog.Logger
	loc   *time.Location
	db    *database.DB // set by Shared
	tasks []*task
	names map[string]bool
	errs  []error
}

type task struct {
	name    string
	spec    string // the schedule as it was given, for Tasks
	sched   schedule
	fn      func(context.Context) error
	running atomic.Bool
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// In sets the time zone for cron and daily schedules, UTC by default.
func In(loc *time.Location) Option { return func(s *Scheduler) { s.loc = loc } }

// New creates a scheduler; log receives each task's first run time at start, task failures and skipped runs.
// Setup errors are reported by Start.
func New(log *slog.Logger, opts ...Option) *Scheduler {
	if log == nil {
		panic("scheduler: New requires a logger")
	}
	s := &Scheduler{log: log, loc: time.UTC, names: make(map[string]bool)}
	for _, opt := range opts {
		opt(s)
	}
	if s.loc == nil {
		s.errs = append(s.errs, errors.New("scheduler: In requires a location"))
		s.loc = time.UTC
	}
	return s
}

// Cron runs fn at the times matched by a five-field cron expression such as "*/5 * * * *".
func (s *Scheduler) Cron(name, expr string, fn func(context.Context) error) {
	c, err := parseCron(expr)
	s.add(name, expr, c, err, fn)
}

// Daily runs fn every day at a time such as "03:30".
func (s *Scheduler) Daily(name, at string, fn func(context.Context) error) {
	c, err := parseDaily(at)
	s.add(name, "daily "+at, c, err, fn)
}

// Every runs fn every d, at the multiples of d since Go's zero time, so time.Hour runs on the hour, UTC.
// The times stay the same across restarts and processes.
func (s *Scheduler) Every(name string, d time.Duration, fn func(context.Context) error) {
	var err error
	if d <= 0 {
		err = fmt.Errorf("interval %s must be positive", d)
	}
	s.add(name, "every "+d.String(), every(d), err, fn)
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

func (s *Scheduler) add(name, spec string, sched schedule, err error, fn func(context.Context) error) {
	switch {
	case !namePattern.MatchString(name):
		err = fmt.Errorf("scheduler: invalid task name %q", name)
	case s.names[name]:
		err = fmt.Errorf("scheduler: task %s is added twice", name)
	case err != nil:
		err = fmt.Errorf("scheduler: task %s: %w", name, err)
	case fn == nil:
		err = fmt.Errorf("scheduler: task %s: nil function", name)
	case sched.next(time.Now().In(s.loc)).IsZero():
		err = fmt.Errorf("scheduler: task %s never runs", name)
	}
	if err != nil {
		s.errs = append(s.errs, err)
		return
	}
	s.names[name] = true
	s.tasks = append(s.tasks, &task{name: name, spec: spec, sched: sched, fn: fn})
}

// Next returns the first time after t at which the task named name runs, in the scheduler's time zone, or false if there is no such task.
// Tests use it to check a schedule without waiting for it.
func (s *Scheduler) Next(name string, t time.Time) (time.Time, bool) {
	for _, tk := range s.tasks {
		if tk.name == name {
			return tk.sched.next(t.In(s.loc)), true
		}
	}
	return time.Time{}, false
}

// Task describes a scheduled task, for commands that list them.
type Task struct {
	Name string
	// Schedule is a cron expression such as "0 * * * *", or a daily time or interval such as "daily 03:00" or "every 5m0s".
	Schedule string
}

// Tasks returns the tasks in the order they were added; Next tells when each runs.
// A task whose setup failed is left out; Start reports why.
func (s *Scheduler) Tasks() []Task {
	out := make([]Task, len(s.tasks))
	for i, tk := range s.tasks {
		out[i] = Task{Name: tk.name, Schedule: tk.spec}
	}
	return out
}

// RunNow runs the task named name once, now, in this process, and returns its error; a panic is returned as an error.
// It fails, without running the task, if the task is already running here or, with Shared, in another process.
// While it runs, the task's scheduled times are skipped as during a scheduled run; its schedule does not change.
// Without Shared, other processes, such as the app's replicas, do not know about the run and may start the task meanwhile.
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	if len(s.errs) > 0 {
		return errors.Join(s.errs...)
	}
	i := slices.IndexFunc(s.tasks, func(t *task) bool { return t.name == name })
	if i < 0 {
		return fmt.Errorf("scheduler: no task named %q", name)
	}
	t := s.tasks[i]
	if !t.running.CompareAndSwap(false, true) {
		return fmt.Errorf("scheduler: task %s is already running", name)
	}
	defer t.running.Store(false)
	if s.db != nil {
		// A command runs it without Start, so the task's row may not exist yet.
		if err := s.register(ctx); err != nil {
			return err
		}
		due := time.Now().UnixMilli()
		ok, err := s.claim(ctx, t, due)
		if err != nil {
			return fmt.Errorf("scheduler: task %s: claim the run: %w", name, err)
		}
		if !ok {
			return fmt.Errorf("scheduler: task %s is already running in another process", name)
		}
		defer s.hold(ctx, t, due)()
	}
	if err := call(logging.With(ctx, slog.String("task", t.name)), t); err != nil {
		return fmt.Errorf("scheduler: task %s: %w", name, err)
	}
	return nil
}

// ID returns "framework.scheduler", so an App can register only one Scheduler.
func (s *Scheduler) ID() cluvarc.ModuleID { return moduleID }

// Start reports every setup error before any task runs; with Shared, it also adds the tasks to the database.
func (s *Scheduler) Start(ctx context.Context) error {
	if len(s.errs) > 0 {
		return errors.Join(s.errs...)
	}
	if len(s.tasks) == 0 {
		return errors.New("scheduler: no tasks; add them with Cron, Daily or Every")
	}
	if s.db != nil {
		return s.register(ctx)
	}
	return nil
}

// Stop has nothing to release; Run has already returned when it is called.
func (s *Scheduler) Stop(context.Context) error { return nil }

// Run starts tasks when they are due until ctx is canceled, then cancels the running tasks and waits for them.
// A task still running at its next time is skipped for that time; times missed while the process was down are not caught up.
func (s *Scheduler) Run(ctx context.Context) error {
	now := time.Now().In(s.loc)
	due := make([]time.Time, len(s.tasks))
	for i, t := range s.tasks {
		due[i] = t.sched.next(now)
		s.log.InfoContext(ctx, "scheduler: task scheduled", "task", t.name, "next", due[i])
	}
	var running sync.WaitGroup
	defer func() {
		running.Wait()
		s.log.InfoContext(ctx, "scheduler: stopped")
	}()
	for {
		first := due[0]
		for _, d := range due[1:] {
			if d.Before(first) {
				first = d
			}
		}
		timer := time.NewTimer(time.Until(first))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		now = time.Now().In(s.loc)
		for i, t := range s.tasks {
			if due[i].After(now) {
				continue
			}
			s.start(ctx, &running, t, due[i])
			if due[i] = t.sched.next(due[i]); !due[i].After(now) {
				due[i] = t.sched.next(now)
			}
		}
	}
}

func (s *Scheduler) start(ctx context.Context, running *sync.WaitGroup, t *task, due time.Time) {
	if !t.running.CompareAndSwap(false, true) {
		s.log.WarnContext(ctx, "scheduler: previous run is still going; skipping this one", "task", t.name)
		return
	}
	running.Go(func() {
		defer t.running.Store(false)
		if s.db != nil {
			// The claim runs here rather than in Run's loop, so a slow database delays no other task.
			ok, err := s.claim(ctx, t, due.UnixMilli())
			switch {
			case err != nil && ctx.Err() == nil:
				s.log.ErrorContext(ctx, "scheduler: cannot claim the run; skipping it", "task", t.name, "error", err)
			case !ok:
				s.log.DebugContext(ctx, "scheduler: another process has the run", "task", t.name)
			}
			if err != nil || !ok {
				return
			}
			defer s.hold(ctx, t, due.UnixMilli())()
		}
		// Records the task logs with its ctx carry its name, as a job handler's carry the job's.
		err := call(logging.With(ctx, slog.String("task", t.name)), t)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			// Shutdown canceled it, which happens on every deploy and is no failure.
			s.log.InfoContext(ctx, "scheduler: task interrupted by shutdown", "task", t.name, "error", err)
		default:
			s.log.ErrorContext(ctx, "scheduler: task failed", "task", t.name, "error", err)
		}
	})
}

func call(ctx context.Context, t *task) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return t.fn(ctx)
}
