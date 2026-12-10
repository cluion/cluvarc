// Package bootstrap is the example's composition root: it builds the modules, wires their routes, listeners, jobs and tasks, and registers them.
package bootstrap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/cli"
	"github.com/cluion/cluvarc/config"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/events"
	"github.com/cluion/cluvarc/examples/api/modules/account"
	"github.com/cluion/cluvarc/examples/api/modules/app"
	"github.com/cluion/cluvarc/examples/api/modules/order"
	"github.com/cluion/cluvarc/examples/api/modules/user"
	"github.com/cluion/cluvarc/queue"
	"github.com/cluion/cluvarc/scheduler"
	"github.com/cluion/cluvarc/storage"
	"github.com/cluion/cluvarc/web"
)

// Config is the example's application configuration.
type Config struct {
	HTTPAddr        string        `env:"HTTP_ADDR"`
	DatabaseURL     config.Secret `env:"DATABASE_URL"`
	DBMaxOpenConns  int           `env:"DB_MAX_OPEN_CONNS"`
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT"`
	// StorageDir holds the files the app writes, such as the welcome messages in outbox/.
	StorageDir string `env:"STORAGE_DIR"`
	// SessionSecure sends the session cookie over HTTPS only; turn it off for local development over plain HTTP.
	SessionSecure bool `env:"SESSION_SECURE"`
}

// Validate checks the configuration before startup.
func (c *Config) Validate() error {
	switch {
	case c.HTTPAddr == "":
		return errors.New("HTTP_ADDR is required")
	case c.DatabaseURL == "":
		return errors.New("DATABASE_URL is required, such as postgres://user:password@127.0.0.1:5432/app")
	case c.DBMaxOpenConns < 1:
		return errors.New("DB_MAX_OPEN_CONNS must be at least 1")
	case c.ShutdownTimeout <= 0:
		return errors.New("SHUTDOWN_TIMEOUT must be positive")
	case c.StorageDir == "":
		return errors.New("STORAGE_DIR is required")
	}
	return nil
}

// DefaultConfig returns the built-in defaults; DATABASE_URL has none.
// Files go to the system temporary directory, so running the example never writes into the source tree.
// The system may clear that directory; set STORAGE_DIR to keep the files.
func DefaultConfig() Config {
	return Config{
		HTTPAddr:        "127.0.0.1:8080",
		DBMaxOpenConns:  10,
		ShutdownTimeout: 10 * time.Second,
		StorageDir:      filepath.Join(os.TempDir(), "cluvarc-api"),
		SessionSecure:   true,
	}
}

// OpenDB prepares the PostgreSQL pool; it connects when the app starts or a migration runs.
func OpenDB(cfg Config) (*database.DB, error) {
	sqlDB, err := sql.Open("pgx", cfg.DatabaseURL.Reveal())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	sqlDB.SetMaxOpenConns(cfg.DBMaxOpenConns)
	return database.New(sqlDB, database.Postgres), nil
}

// App is the wired application: Run serves HTTP, runs queued jobs and scheduled tasks, and Migrator manages the schema without running the app.
// Commands are what the binary offers, from serve to queue work.
type App struct {
	*cluvarc.App
	Server   *web.Server
	Migrator *migration.Migrator
	Commands []cli.Command
}

// New wires the modules on db and mounts their routes; the returned App has not run yet.
// A route error comes back with an App whose serve and route list report it, while the other commands still run.
func New(cfg Config, db *database.DB, log *slog.Logger) (*App, error) {
	disk, err := storage.NewLocal(cfg.StorageDir)
	if err != nil {
		return nil, err
	}
	var sessionOpts []auth.SessionOption
	if !cfg.SessionSecure {
		sessionOpts = append(sessionOpts, auth.InsecureCookie())
	}
	sessions := auth.NewSessions(db, sessionOpts...)
	tokens := auth.NewTokens(db)

	bus := events.NewBus()
	home := app.New(db, log)
	users := user.New(db, bus, disk, log)
	accounts := account.New(users, sessions, tokens, auth.NewThrottle(db))
	orders := order.New(db, users)

	events.Listen(bus, home.UserCreated)

	worker := queue.NewWorker(db, log)
	queue.Handle(worker, user.SendWelcome, users.SendWelcome)

	tasks := scheduler.New(log)
	tasks.Cron("app.report_failed_jobs", "0 * * * *", home.ReportFailedJobs)
	tasks.Daily("auth.prune_sessions", "03:00", sessions.Prune)
	tasks.Daily("auth.prune_tokens", "03:00", tokens.Prune)

	// Framework tables come first; orders migrate after the users table they reference.
	migrator, err := migration.New(db, queue.Migrations(db.Dialect()), auth.Migrations(db.Dialect()), users.Migrations(), orders.Migrations())
	if err != nil {
		return nil, err
	}

	opts := []cluvarc.Option{cluvarc.ShutdownTimeout(cfg.ShutdownTimeout)}
	// The worker and the scheduler can also run alone, each in a process of its own.
	workerApp, scheduleApp := cluvarc.New(opts...), cluvarc.New(opts...)
	if err := workerApp.Register(db, worker); err != nil {
		return nil, err
	}
	if err := scheduleApp.Register(db, tasks); err != nil {
		return nil, err
	}

	router := web.NewRouter(log)
	// Identify the caller by API token first, then by session cookie; routes decide whether a caller is required.
	router.Use(tokens.Middleware, sessions.Middleware)
	home.Routes(router)
	accounts.Routes(router)
	router.Group("/users", users.Routes)
	router.Group("/orders", orders.Routes)
	commands := []cli.Command{
		cli.Migrate(migrator),
		cli.Routes(router),
		cli.App("queue work", "run queued jobs only until interrupted", workerApp),
		cli.Queue(db),
		cli.App("schedule run", "run scheduled tasks only until interrupted", scheduleApp),
		cli.Schedule(tasks),
	}
	h, err := router.Handler()
	if err != nil {
		serve := cli.Command{Name: "serve", Run: func(context.Context, []string, io.Writer) error { return err }}
		return &App{Migrator: migrator, Commands: append([]cli.Command{serve}, commands...)}, err
	}
	server := web.NewServer(cfg.HTTPAddr, h, log)

	a := cluvarc.New(opts...)
	// The database starts first and stops last, after the server, the scheduler and the worker have returned.
	if err := a.Register(db, home, users, accounts, orders, worker, tasks, server); err != nil {
		return nil, err
	}
	return &App{App: a, Server: server, Migrator: migrator, Commands: append([]cli.Command{cli.Serve(a)}, commands...)}, nil
}
