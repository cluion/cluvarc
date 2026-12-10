// Package order handles orders; it needs no start or stop work, so it does not implement Lifecycle.
package order

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/cluion/cluvarc"
)

// ErrUnknownUser reports that the ordering user does not exist.
var ErrUnknownUser = errors.New("order: unknown user")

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

// Place creates an order for the user and returns the order ID.
func (m *Module) Place(ctx context.Context, userID int64) (int64, error) {
	ok, err := m.users.Exists(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("order: check user: %w", err)
	}
	if !ok {
		return 0, fmt.Errorf("%w: %d", ErrUnknownUser, userID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	return m.nextID, nil
}
