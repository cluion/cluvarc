// Package bootstrap is the example's composition root: it builds the modules, mounts their routes and registers them.
package bootstrap

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/migration"
	"go.cluion.com/cluvarc/examples/api/modules/app"
	"go.cluion.com/cluvarc/examples/api/modules/order"
	"go.cluion.com/cluvarc/examples/api/modules/user"
	"go.cluion.com/cluvarc/web"
)

// Config is the example's application configuration.
type Config struct {
	HTTPAddr        string        `env:"HTTP_ADDR"`
	DatabaseURL     string        `env:"DATABASE_URL"`
	DBMaxOpenConns  int           `env:"DB_MAX_OPEN_CONNS"`
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT"`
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
	}
	return nil
}

// DefaultConfig returns the built-in defaults; DATABASE_URL has none.
func DefaultConfig() Config {
	return Config{HTTPAddr: ":8080", DBMaxOpenConns: 10, ShutdownTimeout: 10 * time.Second}
}

// OpenDB prepares the PostgreSQL pool; it connects when the app starts or a migration runs.
func OpenDB(cfg Config) (*database.DB, error) {
	sqlDB, err := sql.Open("pgx", cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	sqlDB.SetMaxOpenConns(cfg.DBMaxOpenConns)
	return database.New(sqlDB, database.Postgres), nil
}

// App is the wired application: Run serves HTTP, and Migrator manages the schema without running the app.
type App struct {
	*cluvarc.App
	Server   *web.Server
	Migrator *migration.Migrator
}

// New wires the modules on db and mounts their routes; the returned App has not run yet.
func New(cfg Config, db *database.DB, log *slog.Logger) (*App, error) {
	home := app.New()
	users := user.New(db)
	orders := order.New(db, users)

	// Sources follow the registration order, so orders migrate after the users table they reference.
	migrator, err := migration.New(db, users.Migrations(), orders.Migrations())
	if err != nil {
		return nil, err
	}

	router := web.NewRouter(log)
	home.Routes(router)
	router.Group("/users", users.Routes)
	router.Group("/orders", orders.Routes)
	h, err := router.Handler()
	if err != nil {
		return nil, err
	}
	server := web.NewServer(cfg.HTTPAddr, h, log)

	a := cluvarc.New(cluvarc.WithShutdownTimeout(cfg.ShutdownTimeout))
	// The database starts first and stops last; the server starts last and stops first.
	if err := a.Register(db, home, users, orders, server); err != nil {
		return nil, err
	}
	return &App{App: a, Server: server, Migrator: migrator}, nil
}
