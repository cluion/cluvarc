// Command app runs the modular example without the web layer: it starts the modules, places orders and shuts down in reverse order.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cluion/cluvarc/config"
	"github.com/cluion/cluvarc/examples/modular/bootstrap"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("app failed", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load(bootstrap.DefaultConfig(), config.Env(os.LookupEnv))
	if err != nil {
		return err
	}
	a, err := bootstrap.New(cfg, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.Run(ctx)
}
