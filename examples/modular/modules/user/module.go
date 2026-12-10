// Package user manages user data; the example keeps it in memory.
package user

import (
	"context"
	"log/slog"
	"sync"

	"github.com/cluion/cluvarc"
)

// Module is the user module.
type Module struct {
	log   *slog.Logger
	mu    sync.RWMutex
	names map[int64]string
}

// New creates the user module.
func New(log *slog.Logger) *Module {
	return &Module{log: log, names: make(map[int64]string)}
}

func (m *Module) ID() cluvarc.ModuleID { return "user" }

// Start loads the initial data.
func (m *Module) Start(context.Context) error {
	m.mu.Lock()
	m.names[1] = "Ada"
	m.mu.Unlock()
	m.log.Info("module started", "module", m.ID())
	return nil
}

func (m *Module) Stop(context.Context) error {
	m.log.Info("module stopped", "module", m.ID())
	return nil
}

// Exists reports whether the user exists.
func (m *Module) Exists(_ context.Context, id int64) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.names[id]
	return ok, nil
}
