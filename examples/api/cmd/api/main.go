// Command api runs the modular HTTP API example; "api help" lists its commands.
//
// Migrations never run on startup; run "api migrate up" before serving.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cluion/cluvarc/cli"
	"github.com/cluion/cluvarc/config"
	"github.com/cluion/cluvarc/examples/api/bootstrap"
	"github.com/cluion/cluvarc/logging"
)

func main() {
	log := logging.New(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, log, os.Args[1:])
	stop()
	os.Exit(cli.Exit(log, err))
}

func run(ctx context.Context, log *slog.Logger, args []string) error {
	cfg, err := config.Load(bootstrap.DefaultConfig(), config.Env(os.LookupEnv))
	if err != nil {
		return err
	}
	db, err := bootstrap.OpenDB(cfg)
	if err != nil {
		return err
	}
	// Serving closes the pool when it stops; this covers the other commands and startup failures.
	defer db.Close()
	// After a route error, a still holds the commands; serve and route list report the error.
	a, err := bootstrap.New(cfg, db, log)
	if a == nil {
		return err
	}
	return cli.Run(ctx, args, os.Stdout, a.Commands...)
}
