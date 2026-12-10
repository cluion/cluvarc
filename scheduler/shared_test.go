package scheduler_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/scheduler"
)

type taskRow struct {
	Name       string `db:"name,pk"`
	LastDue    int64  `db:"last_due"`
	LeaseUntil int64  `db:"lease_until"`
}

var taskRows = database.MustTable[taskRow]("cluvarc_tasks")

func runShared(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		m, err := migration.New(db, scheduler.Migrations(db.Dialect()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		fn(t, db)
	})
}

// startScheduler runs s in the background with real time; the returned function stops it and waits for Run to return.
func startScheduler(t *testing.T, s *scheduler.Scheduler) (stop func()) {
	t.Helper()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}

func TestSharedRunsEachTimeInOneProcess(t *testing.T) {
	runShared(t, func(t *testing.T, db *database.DB) {
		const interval = 200 * time.Millisecond
		var mu sync.Mutex
		runs := make(map[time.Time]int)
		var stops []func()
		for range 3 {
			s := scheduler.New(discard, scheduler.Shared(db))
			s.Every("tick", interval, func(context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				runs[time.Now().Truncate(interval)]++
				return nil
			})
			stops = append(stops, startScheduler(t, s))
		}
		time.Sleep(7 * interval)
		for _, stop := range stops {
			stop()
		}
		mu.Lock()
		defer mu.Unlock()
		for due, n := range runs {
			if n != 1 {
				t.Errorf("the run due at %s ran %d times, want once", due.Format(time.StampMilli), n)
			}
		}
		if len(runs) < 4 {
			t.Errorf("ran at %d times in 7 intervals, want at least 4", len(runs))
		}
	})
}

func TestSharedSkipsWhileAnotherProcessRuns(t *testing.T) {
	runShared(t, func(t *testing.T, db *database.DB) {
		const interval = 100 * time.Millisecond
		var running, most, runs atomic.Int32
		slow := func(context.Context) error {
			runs.Add(1)
			n := running.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(350 * time.Millisecond)
			running.Add(-1)
			return nil
		}
		a := scheduler.New(discard, scheduler.Shared(db))
		a.Every("slow", interval, slow)
		b := scheduler.New(discard, scheduler.Shared(db))
		b.Every("slow", interval, slow)
		stopA, stopB := startScheduler(t, a), startScheduler(t, b)
		time.Sleep(12 * interval)
		stopA()
		stopB()
		if most.Load() != 1 || runs.Load() < 2 {
			t.Fatalf("ran %d times with up to %d at once; want at least 2, one at a time", runs.Load(), most.Load())
		}
		row, err := taskRows.Find(t.Context(), db, "slow")
		if err != nil || row.LeaseUntil != 0 {
			t.Fatalf("after the runs, row = %+v, %v; want the lease ended", row, err)
		}
	})
}

func TestSharedTakesOverAnExpiredLease(t *testing.T) {
	runShared(t, func(t *testing.T, db *database.DB) {
		const interval = 100 * time.Millisecond
		for _, tt := range []struct {
			name  string
			lease time.Duration
			want  bool
		}{
			{"lease held by a running process", time.Hour, false},
			{"lease of a process that stopped", -time.Second, true},
		} {
			// The row says that another process claimed a past run and holds the lease.
			now := time.Now()
			if err := taskRows.Insert(t.Context(), db, &taskRow{Name: "report", LastDue: now.Add(-time.Minute).UnixMilli(), LeaseUntil: now.Add(tt.lease).UnixMilli()}); err != nil {
				t.Fatal(err)
			}
			var runs atomic.Int32
			s := scheduler.New(discard, scheduler.Shared(db))
			s.Every("report", interval, counter(&runs))
			stop := startScheduler(t, s)
			time.Sleep(3 * interval)
			stop()
			if got := runs.Load() > 0; got != tt.want {
				t.Errorf("%s: ran %d times, want runs = %v", tt.name, runs.Load(), tt.want)
			}
			if err := taskRows.Delete(t.Context(), db, "report"); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestSharedNeedsTheMigration(t *testing.T) {
	nop := func(context.Context) error { return nil }
	db := dbtest.Open(t, database.SQLite)
	s := scheduler.New(discard, scheduler.Shared(db))
	s.Every("tick", time.Minute, nop)
	if err := s.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "scheduler.Migrations") {
		t.Fatalf("Start = %v, want it to point to scheduler.Migrations", err)
	}
	s = scheduler.New(discard, scheduler.Shared(nil))
	s.Every("tick", time.Minute, nop)
	if err := s.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "Shared requires a database") {
		t.Fatalf("Start with a nil database = %v", err)
	}
}

func TestEveryRunsAtFixedTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Started half a minute after midnight, a one-minute task first runs at 00:01, not at 00:01:30.
		time.Sleep(30 * time.Second)
		var runs atomic.Int32
		s := scheduler.New(discard)
		s.Every("tick", time.Minute, counter(&runs))
		runFor(t, s, 40*time.Second)
		if runs.Load() != 1 {
			t.Fatalf("ran %d times in the 40 seconds after 00:00:30, want once, at 00:01", runs.Load())
		}
	})
}

func TestSharedRunNow(t *testing.T) {
	runShared(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		var runs atomic.Int32
		var lease atomic.Int64
		// Start has not run, as in a command, so RunNow adds the task's row first.
		s := scheduler.New(discard, scheduler.Shared(db))
		s.Every("report", time.Hour, func(ctx context.Context) error {
			runs.Add(1)
			row, err := taskRows.Find(ctx, db, "report")
			lease.Store(row.LeaseUntil)
			return err
		})
		before := time.Now().UnixMilli()
		if err := s.RunNow(ctx, "report"); err != nil || runs.Load() != 1 {
			t.Fatalf("RunNow = %v after %d runs, want one run", err, runs.Load())
		}
		if lease.Load() <= before {
			t.Errorf("lease during the run = %d, want it held past %d", lease.Load(), before)
		}
		row, err := taskRows.Find(ctx, db, "report")
		if err != nil || row.LeaseUntil != 0 || row.LastDue < before {
			t.Fatalf("after the run, row = %+v, %v; want the run recorded and its lease ended", row, err)
		}

		// While another process holds the lease, the task does not run.
		hour := time.Now().Add(time.Hour).UnixMilli()
		if _, err := taskRows.Query(db).Where("name", "report").Update(ctx, map[string]any{"lease_until": hour}); err != nil {
			t.Fatal(err)
		}
		if err := s.RunNow(ctx, "report"); err == nil || !strings.Contains(err.Error(), "already running in another process") || runs.Load() != 1 {
			t.Errorf("RunNow during another process's run = %v after %d runs; want refused", err, runs.Load())
		}
	})
}
