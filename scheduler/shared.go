package scheduler

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
)

const moduleID cluvarc.ModuleID = "framework.scheduler"

// lease is how long a claimed run counts as going without being renewed, so the other processes take the task over within it when a process stops mid-run.
const lease = time.Minute

// leaseTimeout bounds each update of a run's lease, which may come after shutdown cancels ctx.
const leaseTimeout = 5 * time.Second

// taskRow is a row of cluvarc_tasks; times are Unix milliseconds, as in cluvarc_jobs.
type taskRow struct {
	Name       string `db:"name,pk"`
	LastDue    int64  `db:"last_due"`
	LeaseUntil int64  `db:"lease_until"`
}

var taskRows = database.MustTable[taskRow]("cluvarc_tasks")

//go:embed migrations
var migrations embed.FS

// Migrations returns the migration that creates cluvarc_tasks, the table Shared needs, for the dialect.
func Migrations(d *database.Dialect) migration.Source {
	return migration.Source{Module: moduleID, FS: migrations, Dir: "migrations/" + d.Name()}
}

// Shared lets every process that runs this scheduler on db share its tasks, such as the replicas of an app.
// Each scheduled time runs in one process only, and while a run is going the others skip the task's times, as one process does.
// The processes need the same tasks, schedules and time zone, and clocks kept in sync, such as by NTP.
// A run holds a one-minute lease that its process renews while the task runs; if the process stops, another one takes the task at its first time after the lease runs out.
// It needs the table that Migrations creates, and Start reports it missing.
func Shared(db *database.DB) Option {
	return func(s *Scheduler) {
		if db == nil {
			s.errs = append(s.errs, errors.New("scheduler: Shared requires a database"))
			return
		}
		s.db = db
	}
}

// register adds a row for each task that has none, so claims only update rows.
func (s *Scheduler) register(ctx context.Context) error {
	for _, t := range s.tasks {
		err := taskRows.Insert(ctx, s.db, &taskRow{Name: t.name})
		if err != nil && !database.IsUniqueViolation(err) {
			return fmt.Errorf("scheduler: Shared: register task %s: %w (apply the migration from scheduler.Migrations)", t.name, err)
		}
	}
	return nil
}

// claim takes the run due at due for this process, unless another process took it or still runs the task.
// MySQL counts changed rows rather than matched rows; the update always changes last_due, so the count stays correct.
func (s *Scheduler) claim(ctx context.Context, t *task, due int64) (bool, error) {
	now := time.Now()
	n, err := taskRows.Query(s.db).Where("name", t.name).WhereOp("last_due", database.Lt, due).WhereOp("lease_until", database.Lt, now.UnixMilli()).
		Update(ctx, map[string]any{"last_due": due, "lease_until": now.Add(lease).UnixMilli()})
	return n == 1, err
}

// hold renews the lease of the run due at due until the returned function is called, which ends the lease.
// Database calls use a ctx without cancellation, so a task that finishes during shutdown still ends its lease.
func (s *Scheduler) hold(ctx context.Context, t *task, due int64) (release func()) {
	ctx = context.WithoutCancel(ctx)
	done := make(chan struct{})
	var renewing sync.WaitGroup
	renewing.Go(func() {
		tick := time.NewTicker(lease / 3)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if err := s.setLease(ctx, t, due, time.Now().Add(lease).UnixMilli()); err != nil {
					s.log.WarnContext(ctx, "scheduler: cannot renew the run's lease; another process may start the task", "task", t.name, "error", err)
				}
			}
		}
	})
	return func() {
		close(done)
		renewing.Wait()
		if err := s.setLease(ctx, t, due, 0); err != nil {
			s.log.WarnContext(ctx, "scheduler: cannot end the run's lease; the task waits for it to expire", "task", t.name, "error", err)
		}
	}
}

func (s *Scheduler) setLease(ctx context.Context, t *task, due, until int64) error {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	_, err := taskRows.Query(s.db).Where("name", t.name).Where("last_due", due).Update(ctx, map[string]any{"lease_until": until})
	return err
}
