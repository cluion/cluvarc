// Package order places orders for existing users.
package order

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.cluion.com/cluvarc"
)

// ErrUnknownUser reports that the ordering user does not exist.
var ErrUnknownUser = errors.New("order: unknown user")

// Order is a placed order.
type Order struct {
	ID     int64 `json:"id"`
	UserID int64 `json:"user_id"`
}

// Module is the order module.
type Module struct {
	users  UserReader
	mu     sync.Mutex
	nextID int64
}

// New creates the order module.
func New(users UserReader) *Module {
	return &Module{users: users}
}

func (m *Module) ID() cluvarc.ModuleID { return "order" }

// Place creates an order for the user.
func (m *Module) Place(ctx context.Context, userID int64) (Order, error) {
	ok, err := m.users.Exists(ctx, userID)
	if err != nil {
		return Order{}, fmt.Errorf("order: check user: %w", err)
	}
	if !ok {
		return Order{}, fmt.Errorf("%w: %d", ErrUnknownUser, userID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	return Order{ID: m.nextID, UserID: userID}, nil
}
