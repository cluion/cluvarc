// Package user manages the users stored in the database.
package user

import (
	"context"
	"database/sql"
	"embed"
	"errors"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/migration"
)

// ErrNotFound reports that the user does not exist.
var ErrNotFound = errors.New("user: not found")

// User is a registered user.
type User struct {
	ID    int64  `json:"id" db:"id,pk"`
	Name  string `json:"name" db:"name"`
	Email string `json:"email" db:"email"`
}

var users = database.MustTable[User]("users")

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the user module.
type Module struct {
	db *database.DB
}

// New creates the user module.
func New(db *database.DB) *Module {
	return &Module{db: db}
}

func (m *Module) ID() cluvarc.ModuleID { return "user" }

// Migrations returns the module's schema migrations.
func (m *Module) Migrations() migration.Source {
	return migration.Source{Module: m.ID(), FS: migrations, Dir: "migrations"}
}

// Create stores a new user and returns it with its generated ID.
func (m *Module) Create(ctx context.Context, name, email string) (User, error) {
	u := User{Name: name, Email: email}
	err := users.Insert(ctx, m.db, &u)
	return u, err
}

// Find returns the user with the given ID, or ErrNotFound.
func (m *Module) Find(ctx context.Context, id int64) (User, error) {
	u, err := users.Find(ctx, m.db, id)
	return u, notFound(err)
}

// List returns a page of users ordered by ID.
func (m *Module) List(ctx context.Context, limit, offset int) ([]User, error) {
	return users.Query(m.db).OrderBy("id", database.Asc).Limit(limit).Offset(offset).All(ctx)
}

// Update replaces the user's fields, or returns ErrNotFound.
func (m *Module) Update(ctx context.Context, u User) error {
	return notFound(users.Update(ctx, m.db, u))
}

// Delete deletes the user, or returns ErrNotFound.
func (m *Module) Delete(ctx context.Context, id int64) error {
	return notFound(users.Delete(ctx, m.db, id))
}

// Exists reports whether the user exists; q may be the caller's transaction.
func (m *Module) Exists(ctx context.Context, q database.Executor, id int64) (bool, error) {
	return users.Query(q).Where("id", id).Exists(ctx)
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
