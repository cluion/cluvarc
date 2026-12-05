// Package bootstrap is the example's composition root: it builds the modules, mounts their routes and registers them.
package bootstrap

import (
	"errors"
	"log/slog"
	"time"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/examples/api/modules/app"
	"go.cluion.com/cluvarc/examples/api/modules/order"
	"go.cluion.com/cluvarc/examples/api/modules/user"
	"go.cluion.com/cluvarc/web"
)

// Config is the example's application configuration.
type Config struct {
	HTTPAddr        string        `env:"HTTP_ADDR"`
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT"`
}

// Validate checks the configuration before startup.
func (c *Config) Validate() error {
	if c.HTTPAddr == "" {
		return errors.New("HTTP_ADDR is required")
	}
	if c.ShutdownTimeout <= 0 {
		return errors.New("SHUTDOWN_TIMEOUT must be positive")
	}
	return nil
}

// DefaultConfig returns the built-in defaults.
func DefaultConfig() Config {
	return Config{HTTPAddr: ":8080", ShutdownTimeout: 10 * time.Second}
}

// New wires the modules, mounts their routes and returns an App that has not run yet, with its HTTP server.
func New(cfg Config, log *slog.Logger) (*cluvarc.App, *web.Server, error) {
	home := app.New()
	users := user.New()
	orders := order.New(users)

	router := web.NewRouter(log)
	home.Routes(router)
	router.Group("/users", users.Routes)
	router.Group("/orders", orders.Routes)
	h, err := router.Handler()
	if err != nil {
		return nil, nil, err
	}
	server := web.NewServer(cfg.HTTPAddr, h, log)

	a := cluvarc.New(cluvarc.WithShutdownTimeout(cfg.ShutdownTimeout))
	// The server goes last: it starts after the modules it serves and stops before them.
	if err := a.Register(home, users, orders, server); err != nil {
		return nil, nil, err
	}
	return a, server, nil
}
