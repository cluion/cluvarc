// Package app is the initial application module; in this example it runs the ordering flow once as a Runner and then finishes.
package app

import (
	"context"
	"log/slog"

	"github.com/cluion/cluvarc"
)

// OrderPlacer is the ordering capability that app needs; bootstrap passes in the implementation.
type OrderPlacer interface {
	Place(ctx context.Context, userID int64) (int64, error)
}

// Module is the initial application module.
type Module struct {
	log    *slog.Logger
	orders OrderPlacer
}

// New creates the initial application module.
func New(log *slog.Logger, orders OrderPlacer) *Module {
	return &Module{log: log, orders: orders}
}

func (m *Module) ID() cluvarc.ModuleID { return "app" }

// Run places orders for users 1 and 2; user 2 does not exist, which demonstrates error handling.
func (m *Module) Run(ctx context.Context) error {
	for _, userID := range []int64{1, 2} {
		id, err := m.orders.Place(ctx, userID)
		if err != nil {
			m.log.Warn("place order failed", "user", userID, "error", err)
			continue
		}
		m.log.Info("order placed", "order", id, "user", userID)
	}
	return nil
}
