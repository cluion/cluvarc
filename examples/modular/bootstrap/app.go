// Package bootstrap is the example's composition root and the only place that knows every module.
package bootstrap

import (
	"errors"
	"log/slog"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/examples/modular/modules/app"
	"github.com/cluion/cluvarc/examples/modular/modules/order"
	"github.com/cluion/cluvarc/examples/modular/modules/user"
)

// Config is the example's application configuration.
type Config struct {
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT"`
}

// Validate checks the configuration before startup.
func (c *Config) Validate() error {
	if c.ShutdownTimeout <= 0 {
		return errors.New("SHUTDOWN_TIMEOUT must be positive")
	}
	return nil
}

// DefaultConfig returns the built-in defaults.
func DefaultConfig() Config {
	return Config{ShutdownTimeout: 10 * time.Second}
}

// New wires all modules together and returns an App that has not run yet.
func New(cfg Config, log *slog.Logger) (*cluvarc.App, error) {
	users := user.New(log)
	orders := order.New(users)
	main := app.New(log, orders)

	a := cluvarc.New(cluvarc.ShutdownTimeout(cfg.ShutdownTimeout))
	// Registration order is start order: register dependencies first.
	if err := a.Register(users, orders, main); err != nil {
		return nil, err
	}
	return a, nil
}
