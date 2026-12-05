// Package user manages users; the example keeps them in memory.
package user

import (
	"context"
	"errors"
	"sync"

	"go.cluion.com/cluvarc"
)

// ErrNotFound reports that the user does not exist.
var ErrNotFound = errors.New("user: not found")

// User is a registered user.
type User struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Module is the user module.
type Module struct {
	mu     sync.RWMutex
	users  map[int64]User
	nextID int64
}

// New creates the user module.
func New() *Module {
	return &Module{users: make(map[int64]User)}
}

func (m *Module) ID() cluvarc.ModuleID { return "user" }

// Create stores a new user and returns it with its ID.
func (m *Module) Create(_ context.Context, name, email string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	u := User{ID: m.nextID, Name: name, Email: email}
	m.users[u.ID] = u
	return u, nil
}

// Find returns the user with the given ID, or ErrNotFound.
func (m *Module) Find(_ context.Context, id int64) (User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

// Exists reports whether the user exists.
func (m *Module) Exists(_ context.Context, id int64) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.users[id]
	return ok, nil
}
