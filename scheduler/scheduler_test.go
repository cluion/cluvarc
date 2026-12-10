package scheduler_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cluion/cluvarc/scheduler"
)

var discard = slog.New(slog.DiscardHandler)

// runFor starts s, lets d of fake time pass, then stops it and waits for Run to return.
// If Run never returns, synctest reports a deadlock.
func runFor(t *testing.T, s *scheduler.Scheduler, d time.Duration) {
	t.Helper()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	time.Sleep(d)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func counter(n *atomic.Int32) func(context.Context) error {
	return func(context.Context) error {
		n.Add(1)
		return nil
	}
}

// lockedBuffer collects log output written by concurrent tasks.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), s)
}

func TestRunsTasksOnSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The fake clock starts at midnight UTC.
		var ticks, fives, nine atomic.Int32
		s := scheduler.New(discard)
		s.Every("tick", time.Minute, counter(&ticks))
		s.Cron("five", "*/5 * * * *", counter(&fives))
		s.Daily("nine", "09:00", counter(&nine))
		runFor(t, s, 10*time.Minute+30*time.Second)
		if ticks.Load() != 10 || fives.Load() != 2 || nine.Load() != 0 {
			t.Fatalf("ran tick %d, five %d, nine %d times; want 10, 2, 0", ticks.Load(), fives.Load(), nine.Load())
		}
	})
}

func TestTimeZone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Midnight UTC is 08:00 in UTC+8, so 09:00 there comes after one hour.
		var runs atomic.Int32
		s := scheduler.New(discard, scheduler.In(time.FixedZone("UTC+8", 8*60*60)))
		s.Daily("morning", "09:00", counter(&runs))
		runFor(t, s, 61*time.Minute)
		if runs.Load() != 1 {
			t.Fatalf("ran %d times, want once", runs.Load())
		}
	})
}

func TestSkipsOverlappingRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log lockedBuffer
		var runs atomic.Int32
		s := scheduler.New(slog.New(slog.NewTextHandler(&log, nil)))
		s.Every("slow", time.Minute, func(context.Context) error {
			runs.Add(1)
			time.Sleep(150 * time.Second)
			return nil
		})
		// Runs start at 1m and 4m; the ticks at 2m, 3m and 5m find the task still running.
		runFor(t, s, 5*time.Minute+30*time.Second)
		if runs.Load() != 2 || log.count("skipping") != 3 {
			t.Fatalf("ran %d times and skipped %d; want 2 and 3", runs.Load(), log.count("skipping"))
		}
	})
}

func TestFailuresAreLoggedAndDoNotStopTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log lockedBuffer
		s := scheduler.New(slog.New(slog.NewTextHandler(&log, nil)))
		s.Every("failing", time.Minute, func(context.Context) error { return errors.New("disk full") })
		s.Every("panicking", time.Minute, func(context.Context) error { panic("bug") })
		runFor(t, s, 2*time.Minute+30*time.Second)
		if log.count("disk full") != 2 || log.count("panic: bug") != 2 {
			t.Fatalf("log =\n%s\nwant two failures of each task", log.buf.String())
		}
	})
}

func TestShutdownCancelsRunningTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var canceled atomic.Bool
		var log lockedBuffer
		s := scheduler.New(slog.New(slog.NewTextHandler(&log, nil)))
		s.Every("long", time.Minute, func(ctx context.Context) error {
			<-ctx.Done()
			canceled.Store(true)
			return ctx.Err()
		})
		runFor(t, s, 90*time.Second)
		if !canceled.Load() {
			t.Fatal("the running task should see its context canceled")
		}
		if log.count("level=ERROR") != 0 || log.count("interrupted by shutdown") != 1 {
			t.Fatalf("log =\n%s\nwant the canceled task reported once at info level", log.buf.String())
		}
	})
}

func TestStartReportsSetupErrors(t *testing.T) {
	nop := func(context.Context) error { return nil }
	tests := []struct {
		name  string
		setup func(s *scheduler.Scheduler)
		want  string
	}{
		{"no tasks", func(*scheduler.Scheduler) {}, "no tasks"},
		{"bad cron", func(s *scheduler.Scheduler) { s.Cron("a", "* * *", nop) }, "want 5 fields"},
		{"bad daily", func(s *scheduler.Scheduler) { s.Daily("a", "25:00", nop) }, `daily time "25:00"`},
		{"zero interval", func(s *scheduler.Scheduler) { s.Every("a", 0, nop) }, "must be positive"},
		{"never runs", func(s *scheduler.Scheduler) { s.Cron("a", "0 0 30 2 *", nop) }, "never runs"},
		{"bad name", func(s *scheduler.Scheduler) { s.Every("Report", time.Minute, nop) }, "invalid task name"},
		{"duplicate", func(s *scheduler.Scheduler) {
			s.Every("a", time.Minute, nop)
			s.Every("a", time.Hour, nop)
		}, "added twice"},
		{"nil function", func(s *scheduler.Scheduler) { s.Every("a", time.Minute, nil) }, "nil function"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := scheduler.New(discard)
			tt.setup(s)
			if err := s.Start(t.Context()); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Start = %v, want containing %q", err, tt.want)
			}
		})
	}
	s := scheduler.New(discard, scheduler.In(nil))
	s.Every("a", time.Minute, nop)
	if err := s.Start(t.Context()); err == nil {
		t.Fatal("a nil location should be reported")
	}
}

func TestNext(t *testing.T) {
	nop := func(context.Context) error { return nil }
	s := scheduler.New(discard, scheduler.In(time.FixedZone("UTC+8", 8*60*60)))
	s.Cron("five", "*/5 * * * *", nop)
	s.Daily("morning", "09:00", nop)
	s.Every("hourly", time.Hour, nop)
	at := time.Date(2026, 12, 6, 1, 2, 0, 0, time.UTC) // 09:02 in UTC+8
	for name, want := range map[string]time.Time{
		"five":    time.Date(2026, 12, 6, 1, 5, 0, 0, time.UTC),
		"morning": time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC),
		"hourly":  time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC),
	} {
		if got, ok := s.Next(name, at); !ok || !got.Equal(want) || got.Location().String() != "UTC+8" {
			t.Errorf("Next(%s) = %v, %t; want %v in UTC+8", name, got, ok, want)
		}
	}
	if _, ok := s.Next("missing", at); ok {
		t.Error("Next of a missing task should report false")
	}
}

func TestRunNow(t *testing.T) {
	ctx := t.Context()
	boom := errors.New("boom")
	var runs atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s := scheduler.New(discard)
	s.Every("report", time.Hour, counter(&runs))
	s.Every("failing", time.Hour, func(context.Context) error { return boom })
	s.Every("panicking", time.Hour, func(context.Context) error { panic("oops") })
	s.Every("slow", time.Hour, func(context.Context) error {
		close(started)
		<-release
		return nil
	})

	if err := s.RunNow(ctx, "report"); err != nil || runs.Load() != 1 {
		t.Fatalf("RunNow(report) = %v after %d runs; want one run and no error", err, runs.Load())
	}
	if err := s.RunNow(ctx, "failing"); !errors.Is(err, boom) || !strings.Contains(err.Error(), "task failing") {
		t.Errorf("RunNow(failing) = %v, want boom naming the task", err)
	}
	if err := s.RunNow(ctx, "panicking"); err == nil || !strings.Contains(err.Error(), "panic: oops") {
		t.Errorf("RunNow(panicking) = %v, want the panic as an error", err)
	}
	if err := s.RunNow(ctx, "missing"); err == nil || !strings.Contains(err.Error(), `no task named "missing"`) {
		t.Errorf("RunNow(missing) = %v, want no task named", err)
	}

	// A second run of a task that is running fails without running it.
	done := make(chan error, 1)
	go func() { done <- s.RunNow(ctx, "slow") }()
	<-started
	if err := s.RunNow(ctx, "slow"); err == nil || !strings.Contains(err.Error(), "task slow is already running") {
		t.Errorf("second RunNow(slow) = %v, want already running", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("first RunNow(slow) = %v", err)
	}

	broken := scheduler.New(discard)
	broken.Every("report", time.Hour, counter(&runs))
	broken.Cron("bad", "* * *", counter(&runs))
	if err := broken.RunNow(ctx, "report"); err == nil || !strings.Contains(err.Error(), "want 5 fields") || runs.Load() != 1 {
		t.Errorf("RunNow with a setup error = %v after %d runs; want the setup error and no run", err, runs.Load())
	}
}
