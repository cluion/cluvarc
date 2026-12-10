// Package order places orders for existing users.
package order

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
)

// ErrUnknownUser reports that the ordering user does not exist.
var ErrUnknownUser = errors.New("order: unknown user")

// Order is a placed order.
type Order struct {
	ID     int64 `json:"id" db:"id,pk"`
	UserID int64 `json:"user_id" db:"user_id"`
}

var orders = database.MustTable[Order]("orders")

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the order module.
type Module struct {
	db    *database.DB
	users UserReader
}

// New creates the order module.
func New(db *database.DB, users UserReader) *Module {
	return &Module{db: db, users: users}
}

func (m *Module) ID() cluvarc.ModuleID { return "order" }

// Migrations returns the module's schema migrations; they reference the users table, so user must migrate first.
func (m *Module) Migrations() migration.Source {
	return migration.Source{Module: m.ID(), FS: migrations, Dir: "migrations"}
}

// Place creates an order for the user; the user check and the insert run in one transaction.
func (m *Module) Place(ctx context.Context, userID int64) (Order, error) {
	o := Order{UserID: userID}
	err := m.db.Transaction(ctx, func(ctx context.Context) error {
		ok, err := m.users.Exists(ctx, userID)
		if err != nil {
			return fmt.Errorf("order: check user: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: %d", ErrUnknownUser, userID)
		}
		return orders.Insert(ctx, m.db, &o)
	})
	return o, err
}
