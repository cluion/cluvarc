package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/migration"
	"go.cluion.com/cluvarc/queue"
	"go.cluion.com/cluvarc/web"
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
			return app.Run(ctx)
		},
	}
}

// Modules is a command that runs only mods, as an application of their own, until the context is canceled.
// Use it for a process that does part of the work, such as Modules("queue work", "run queued jobs", db, worker).
func Modules(name, text string, mods ...cluvarc.Module) Command {
	return Command{
		Name:  name,
		Usage: []Usage{{Text: text + " until interrupted"}},
		Run: func(ctx context.Context, args []string, _ io.Writer) error {
			if len(args) > 0 {
				return fmt.Errorf("%w: %s takes no arguments", ErrUsage, name)
			}
			a := cluvarc.New()
			if err := a.Register(mods...); err != nil {
				return err
			}
			return a.Run(ctx)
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
				report(out, "applied", done)
				return err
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
				report(out, "rolled back", done)
				return err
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
		if s.AppliedAt.IsZero() {
			fmt.Fprintf(tw, "%s\t%s\n", s.State, s)
		} else {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.State, s, s.AppliedAt.Local().Format("2006-01-02 15:04:05"))
		}
	}
	return tw.Flush()
}

func report(out io.Writer, verb string, done []migration.Status) {
	if len(done) == 0 {
		fmt.Fprintf(out, "nothing %s\n", verb)
	}
	for _, s := range done {
		fmt.Fprintf(out, "%s %s\n", verb, s)
	}
}

// Routes is the "route list" command, which lists r's routes sorted by path.
func Routes(r *web.Router) Command {
	return Command{
		Name:  "route list",
		Usage: []Usage{{Text: "list the registered routes"}},
		Run: func(_ context.Context, args []string, out io.Writer) error {
			if len(args) > 0 {
				return fmt.Errorf("%w: route list takes no arguments", ErrUsage)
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

// Queue is the "queue" command, which lists failed jobs and makes them run again.
func Queue(db database.Executor) Command {
	return Command{
		Name: "queue",
		Usage: []Usage{
			{"failed [n]", "list the last n failed jobs, 20 by default"},
			{"retry <id>", "run a failed job again with a fresh set of attempts"},
		},
		Run: func(ctx context.Context, args []string, out io.Writer) error {
			switch {
			case len(args) >= 1 && len(args) <= 2 && args[0] == "failed":
				limit := 20
				if len(args) == 2 {
					n, err := strconv.Atoi(args[1])
					if err != nil || n < 1 {
						return fmt.Errorf("%w: the number of jobs must be positive, got %q", ErrUsage, args[1])
					}
					limit = n
				}
				return failed(ctx, db, limit, out)
			case len(args) == 2 && args[0] == "retry":
				id, err := strconv.ParseInt(args[1], 10, 64)
				if err != nil || id < 1 {
					return fmt.Errorf("%w: job id must be a positive number, got %q", ErrUsage, args[1])
				}
				if err := queue.Retry(ctx, db, id); err != nil {
					return err
				}
				fmt.Fprintf(out, "job %d will run again\n", id)
				return nil
			}
			return fmt.Errorf("%w: unknown queue arguments %q", ErrUsage, args)
		},
	}
}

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
		// Payloads are left out: they can be large or hold personal data.
		fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%s\n", j.ID, j.Job, j.Attempts, j.FailedAt.Local().Format("2006-01-02 15:04:05"), strings.Join(strings.Fields(j.Error), " "))
	}
	return tw.Flush()
}
