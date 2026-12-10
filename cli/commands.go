package cli

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/queue"
	"github.com/cluion/cluvarc/scheduler"
	"github.com/cluion/cluvarc/web"
)

// Serve is the "serve" command, the default: it runs app until the context is canceled, such as by SIGINT.
func Serve(app cluvarc.Runner) Command {
	return Command{
		Name:  "serve",
		Usage: []Usage{{Text: "run the application until interrupted; the default command"}},
		Run: func(ctx context.Context, args []string, _ io.Writer) error {
			if len(args) > 0 {
				return fmt.Errorf("%w: serve takes no arguments", ErrUsage)
			}
			return run(ctx, app)
		},
	}
}

// App is a command that runs app, as Serve does under another name; text is its line in help, so say how it ends.
// Use it for a process that does part of the work, with an App that registers only some modules:
// App("queue work", "run queued jobs until interrupted", workerApp), where workerApp is built with the same options as the main App.
func App(name, text string, app cluvarc.Runner) Command {
	return Command{
		Name:  name,
		Usage: []Usage{{Text: text}},
		Run: func(ctx context.Context, args []string, _ io.Writer) error {
			if len(args) > 0 {
				return fmt.Errorf("%w: %s takes no arguments", ErrUsage, name)
			}
			return run(ctx, app)
		},
	}
}

// Migrate is the "migrate" command, which applies, lists and rolls back m's migrations.
func Migrate(m *migration.Migrator) Command {
	return Command{
		Name: "migrate",
		Usage: []Usage{
			{"up [module]", "apply pending migrations, of every module or one"},
			{"status", "list every migration and its state"},
			{"rollback <module> [n]", "roll back the module's last n migrations, 1 by default"},
		},
		Run: func(ctx context.Context, args []string, out io.Writer) error {
			if len(args) == 0 {
				return fmt.Errorf("%w: migrate needs a subcommand", ErrUsage)
			}
			switch {
			case args[0] == "up" && len(args) <= 2:
				var done []migration.Status
				var err error
				if len(args) == 2 {
					done, err = m.UpModule(ctx, cluvarc.ModuleID(args[1]))
				} else {
					done, err = m.Up(ctx)
				}
				return report(out, "applied", done, err)
			case args[0] == "status" && len(args) == 1:
				return status(ctx, m, out)
			case args[0] == "rollback" && (len(args) == 2 || len(args) == 3):
				steps := 1
				if len(args) == 3 {
					n, err := strconv.Atoi(args[2])
					if err != nil || n < 1 {
						return fmt.Errorf("%w: rollback steps must be a positive number, got %q", ErrUsage, args[2])
					}
					steps = n
				}
				done, err := m.Rollback(ctx, cluvarc.ModuleID(args[1]), steps)
				return report(out, "rolled back", done, err)
			case args[0] == "rollback" && len(args) == 1:
				return fmt.Errorf("%w: rollback needs a module", ErrUsage)
			}
			return fmt.Errorf("%w: unknown migrate arguments %q", ErrUsage, args)
		},
	}
}

func status(ctx context.Context, m *migration.Migrator, out io.Writer) error {
	list, err := m.Status(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, s := range list {
		applied := "-"
		if !s.AppliedAt.IsZero() {
			applied = s.AppliedAt.Local().Format(timeLayout)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.State, s, applied)
	}
	return tw.Flush()
}

// report lists what a migrate command did, which may be part of the work when err is not nil, and returns err.
func report(out io.Writer, verb string, done []migration.Status, err error) error {
	if len(done) == 0 && err == nil {
		fmt.Fprintf(out, "nothing %s\n", verb)
	}
	for _, s := range done {
		fmt.Fprintf(out, "%s %s\n", verb, s)
	}
	return err
}

// Routes is the "route list" command, which lists r's routes sorted by path.
// It fails with r's registration errors, as Handler does, instead of listing routes that cannot be served.
func Routes(r *web.Router) Command {
	return Command{
		Name:  "route list",
		Usage: []Usage{{Text: "list the registered routes"}},
		Run: func(_ context.Context, args []string, out io.Writer) error {
			if len(args) > 0 {
				return fmt.Errorf("%w: route list takes no arguments", ErrUsage)
			}
			if _, err := r.Handler(); err != nil {
				return err
			}
			routes := r.Routes()
			slices.SortStableFunc(routes, func(a, b web.Route) int { return cmp.Compare(a.Path, b.Path) })
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			for _, rt := range routes {
				fmt.Fprintf(tw, "%s\t%s\n", rt.Method, rt.Path)
			}
			return tw.Flush()
		},
	}
}

// Schedule is the "schedule" command, which lists s's tasks with their next run in the scheduler's time zone and runs one now.
// An App that cli.App names "schedule run" keeps that name, since the longest matching name wins.
func Schedule(s *scheduler.Scheduler) Command {
	return Command{
		Name: "schedule",
		Usage: []Usage{
			{"list", "list the scheduled tasks and when each runs next"},
			{"now <task>", "run a task once now, in this process, as scheduler.RunNow does"},
		},
		Run: func(ctx context.Context, args []string, out io.Writer) error {
			if len(args) == 0 {
				return fmt.Errorf("%w: schedule needs a command: list or now", ErrUsage)
			}
			switch sub, rest := args[0], args[1:]; {
			case sub == "now":
				if len(rest) != 1 {
					return fmt.Errorf("%w: schedule now needs one task name", ErrUsage)
				}
				if err := s.RunNow(ctx, rest[0]); err != nil {
					return err
				}
				fmt.Fprintf(out, "task %s done\n", rest[0])
				return nil
			case sub != "list":
				return fmt.Errorf("%w: unknown schedule command %q", ErrUsage, sub)
			case len(rest) > 0:
				return fmt.Errorf("%w: schedule list takes no arguments", ErrUsage)
			}
			now := time.Now()
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "TASK\tSCHEDULE\tNEXT RUN")
			for _, t := range s.Tasks() {
				next, _ := s.Next(t.Name, now)
				fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Name, t.Schedule, next.Format(timeLayout))
			}
			return tw.Flush()
		},
	}
}

// Queue is the "queue" command, which inspects jobs, runs failed ones again and deletes them.
func Queue(db database.Executor) Command {
	return Command{
		Name: "queue",
		Usage: []Usage{
			{"failed [n]", "list the last n failed jobs, 20 by default"},
			{"list [n]", "list the next n pending and running jobs, 20 by default"},
			{"stats", "count jobs by name and status, with how long the oldest ready job has waited"},
			{"show <id>", "show one job with its payload and full error"},
			{"retry <id>", "run a failed job again with a fresh set of attempts"},
			{"forget <id>", "delete a failed or pending job"},
			{"flush", "delete every failed job"},
		},
		Run: func(ctx context.Context, args []string, out io.Writer) error {
			if len(args) == 0 {
				return fmt.Errorf("%w: queue needs a command: failed, list, stats, show, retry, forget or flush", ErrUsage)
			}
			sub, rest := args[0], args[1:]
			switch sub {
			case "failed", "list":
				limit, err := count(sub, rest)
				if err != nil {
					return err
				}
				if sub == "failed" {
					return failed(ctx, db, limit, out)
				}
				return queued(ctx, db, limit, out)
			case "show", "retry", "forget":
				if len(rest) != 1 {
					return fmt.Errorf("%w: queue %s needs one job id", ErrUsage, sub)
				}
				id, err := strconv.ParseInt(rest[0], 10, 64)
				if err != nil || id < 1 {
					return fmt.Errorf("%w: job id must be a positive number, got %q", ErrUsage, rest[0])
				}
				missing := "no failed job"
				switch sub {
				case "show":
					return show(ctx, db, id, out)
				case "retry":
					err = queue.Retry(ctx, db, id)
				default:
					err = queue.Forget(ctx, db, id)
					missing = "no failed or pending job"
				}
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("%s %d", missing, id)
				}
				if err != nil {
					return err
				}
				if sub == "retry" {
					fmt.Fprintf(out, "job %d will run again\n", id)
				} else {
					fmt.Fprintf(out, "job %d deleted\n", id)
				}
				return nil
			case "stats":
				if len(rest) != 0 {
					return fmt.Errorf("%w: queue stats takes no arguments", ErrUsage)
				}
				return stats(ctx, db, out)
			case "flush":
				if len(rest) != 0 {
					return fmt.Errorf("%w: queue flush takes no arguments", ErrUsage)
				}
				n, err := queue.Flush(ctx, db)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "deleted %d failed jobs\n", n)
				return nil
			}
			return fmt.Errorf("%w: unknown queue command %q", ErrUsage, sub)
		},
	}
}

// count parses the optional number of jobs to list.
func count(sub string, args []string) (int, error) {
	switch len(args) {
	case 0:
		return 20, nil
	case 1:
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%w: the number of jobs must be positive, got %q", ErrUsage, args[0])
		}
		return n, nil
	}
	return 0, fmt.Errorf("%w: queue %s takes at most one number", ErrUsage, sub)
}

// timeLayout shows local times with their offset, as the logs do.
const timeLayout = "2006-01-02 15:04:05 -0700"

func failed(ctx context.Context, db database.Executor, limit int, out io.Writer) error {
	jobs, err := queue.Failed(ctx, db, limit)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		fmt.Fprintln(out, "no failed jobs")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tJOB\tATTEMPTS\tFAILED AT\tERROR")
	for _, j := range jobs {
		// Payloads are left out: they can be large or hold personal data; queue show prints one.
		// Only the first line fits a row; a panic's stack trace follows it.
		msg, rest, more := strings.Cut(j.Error, "\n")
		if msg = strings.Join(strings.Fields(msg), " "); more && strings.TrimSpace(rest) != "" {
			msg += " ..."
		}
		fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%s\n", j.ID, j.Job, j.Attempts, j.FailedAt.Local().Format(timeLayout), msg)
	}
	return tw.Flush()
}

func queued(ctx context.Context, db database.Executor, limit int, out io.Writer) error {
	jobs, err := queue.Queued(ctx, db, limit)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		fmt.Fprintln(out, "no pending or running jobs")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tJOB\tSTATUS\tATTEMPTS\tAVAILABLE AT")
	for _, j := range jobs {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\n", j.ID, j.Job, j.Status, j.Attempts, j.AvailableAt.Local().Format(timeLayout))
	}
	return tw.Flush()
}

func stats(ctx context.Context, db database.Executor, out io.Writer) error {
	list, err := queue.Stats(ctx, db)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(out, "no jobs")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tPENDING\tRUNNING\tFAILED\tLONGEST WAIT")
	for _, s := range list {
		wait := "-"
		if !s.OldestReady.IsZero() {
			wait = time.Since(s.OldestReady).Round(time.Second).String()
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\n", s.Job, s.Pending, s.Running, s.Failed, wait)
	}
	return tw.Flush()
}

func show(ctx context.Context, db database.Executor, id int64, out io.Writer) error {
	j, err := queue.Get(ctx, db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("no job %d", id)
	}
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "id:\t%d\njob:\t%s\nstatus:\t%s\nattempts:\t%d\n", j.ID, j.Job, j.Status, j.Attempts)
	for _, t := range []struct {
		name string
		at   time.Time
	}{{"created at", j.CreatedAt}, {"available at", j.AvailableAt}, {"reserved until", j.ReservedUntil}, {"failed at", j.FailedAt}} {
		if !t.at.IsZero() {
			fmt.Fprintf(tw, "%s:\t%s\n", t.name, t.at.Local().Format(timeLayout))
		}
	}
	fmt.Fprintf(tw, "payload:\t%s\n", j.Payload)
	if err := tw.Flush(); err != nil {
		return err
	}
	if j.Error != "" {
		fmt.Fprintf(out, "error:\n  %s\n", strings.ReplaceAll(strings.TrimRight(j.Error, "\n"), "\n", "\n  "))
	}
	return nil
}
