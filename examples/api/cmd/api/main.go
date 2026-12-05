// Command api runs the modular HTTP API example, or migrates its database.
//
//	api [serve]                        serve HTTP, run queued jobs and scheduled tasks until SIGINT or SIGTERM
//	api migrate up [module]            apply pending migrations, of every module or one
//	api migrate status                 list every migration and its state
//	api migrate rollback module [n]    roll back the module's last n migrations, 1 by default
//
// Migrations never run on startup; run "api migrate up" before serving.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"text/tabwriter"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/config"
	"go.cluion.com/cluvarc/database/migration"
	"go.cluion.com/cluvarc/examples/api/bootstrap"
	"go.cluion.com/cluvarc/logging"
)

var errUsage = errors.New("usage: api [serve] | api migrate up [module] | api migrate status | api migrate rollback module [n]")

func main() {
	log := logging.New(os.Stderr, logging.Options{})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, log, os.Args[1:])
	stop()
	if err != nil {
		log.Error("api failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, args []string) error {
	serve := len(args) == 0 || len(args) == 1 && args[0] == "serve"
	if !serve && (len(args) < 2 || args[0] != "migrate") {
		return errUsage
	}
	cfg, err := config.Load(bootstrap.DefaultConfig(), config.Env(os.LookupEnv))
	if err != nil {
		return err
	}
	db, err := bootstrap.OpenDB(cfg)
	if err != nil {
		return err
	}
	// Run closes the pool when it stops; this covers migrate and startup failures.
	defer db.Close()
	a, err := bootstrap.New(cfg, db, log)
	if err != nil {
		return err
	}
	if serve {
		return a.Run(ctx)
	}
	return migrate(ctx, a.Migrator, args[1:], os.Stdout)
}

func migrate(ctx context.Context, m *migration.Migrator, args []string, out io.Writer) error {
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
	case args[0] == "rollback" && (len(args) == 2 || len(args) == 3):
		steps := 1
		if len(args) == 3 {
			n, err := strconv.Atoi(args[2])
			if err != nil {
				return fmt.Errorf("rollback steps must be a number: %w", errUsage)
			}
			steps = n
		}
		done, err := m.Rollback(ctx, cluvarc.ModuleID(args[1]), steps)
		report(out, "rolled back", done)
		return err
	}
	return errUsage
}

func report(out io.Writer, verb string, done []migration.Status) {
	if len(done) == 0 {
		fmt.Fprintf(out, "nothing %s\n", verb)
	}
	for _, s := range done {
		fmt.Fprintf(out, "%s %s\n", verb, s)
	}
}
