// Package user manages the users stored in the database.
package user

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/auth"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/migration"
	"go.cluion.com/cluvarc/events"
	"go.cluion.com/cluvarc/examples/api/modules/user/usercontract"
	"go.cluion.com/cluvarc/password"
	"go.cluion.com/cluvarc/storage"
)

// Errors returned by the module.
var (
	ErrNotFound   = errors.New("user: not found")
	ErrEmailTaken = errors.New("user: email is already registered")
)

// User is a registered user.
type User struct {
	ID    int64  `json:"id" db:"id,pk"`
	Name  string `json:"name" db:"name"`
	Email string `json:"email" db:"email"`
	// PasswordHash is empty for users created before passwords existed; they cannot sign in.
	PasswordHash string `json:"-" db:"password_hash"`
}

var users = database.MustTable[User]("users")

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the user module.
type Module struct {
	db   *database.DB
	bus  *events.Bus
	disk storage.Disk
	log  *slog.Logger
}

// New creates the user module; it publishes its events on bus and writes welcome messages to disk.
func New(db *database.DB, bus *events.Bus, disk storage.Disk, log *slog.Logger) *Module {
	return &Module{db: db, bus: bus, disk: disk, log: log}
}

func (m *Module) ID() cluvarc.ModuleID { return "user" }

// Migrations returns the module's schema migrations.
func (m *Module) Migrations() migration.Source {
	return migration.Source{Module: m.ID(), FS: migrations, Dir: "migrations"}
}

// Create stores a new user, queues its welcome message in the same transaction and then publishes usercontract.Created.
// The email is stored in lower case, so it is unique regardless of case.
func (m *Module) Create(ctx context.Context, name, email, pw string) (User, error) {
	// Hash before the transaction, so the deliberately slow hash does not hold a connection.
	hash, err := password.Hash(ctx, pw)
	if err != nil {
		return User{}, err
	}
	u := User{Name: name, Email: strings.ToLower(email), PasswordHash: hash}
	err = m.db.Transaction(ctx, func(tx *database.Tx) error {
		if err := m.checkEmail(ctx, tx, u.Email, 0); err != nil {
			return err
		}
		if err := users.Insert(ctx, tx, &u); err != nil {
			return err
		}
		return SendWelcome.Dispatch(ctx, tx, Welcome{UserID: u.ID})
	})
	if err != nil {
		return User{}, err
	}
	// Listeners run right away, so the event is published only after the commit.
	// The user exists by now, so a failed listener is logged rather than failing the request.
	if err := events.Publish(ctx, m.bus, usercontract.Created{UserID: u.ID}); err != nil {
		m.log.ErrorContext(ctx, "user: listeners of Created failed", "user_id", u.ID, "error", err)
	}
	return u, nil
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

// Update changes the user's name and email, or returns ErrNotFound; the password is left as it is.
func (m *Module) Update(ctx context.Context, u User) (User, error) {
	u.Email = strings.ToLower(u.Email)
	if err := m.checkEmail(ctx, m.db, u.Email, u.ID); err != nil {
		return User{}, err
	}
	n, err := users.Query(m.db).Where("id", u.ID).Update(ctx, map[string]any{"name": u.Name, "email": u.Email})
	if err != nil {
		return User{}, err
	}
	if n == 0 {
		return User{}, ErrNotFound
	}
	return u, nil
}

// Delete deletes the user and signs them out everywhere, or returns ErrNotFound.
func (m *Module) Delete(ctx context.Context, id int64) error {
	return m.db.Transaction(ctx, func(tx *database.Tx) error {
		if err := notFound(users.Delete(ctx, tx, id)); err != nil {
			return err
		}
		return auth.RevokeUser(ctx, tx, strconv.FormatInt(id, 10))
	})
}

// checkEmail returns ErrEmailTaken when another user has the email; the unique index still guards against races.
func (m *Module) checkEmail(ctx context.Context, q database.Executor, email string, self int64) error {
	taken, err := users.Query(q).Where("email", email).WhereOp("id", database.Ne, self).Exists(ctx)
	if err != nil {
		return err
	}
	if taken {
		return ErrEmailTaken
	}
	return nil
}

// dummyHash is checked when no password is stored, so a login takes as long whether or not the email exists.
// It is the hash of a random password that was thrown away.
const dummyHash = "$argon2id$v=19$m=19456,t=2,p=1$uqOGtR6ooX+rA+Dgv2e6jw$pJRqKOEcen1Q8jqVyIuOzSArKt6ekrNrkJgSNPh/sM4"

// Authenticate returns the ID of the user with this email and password; ok is false when they do not match.
func (m *Module) Authenticate(ctx context.Context, email, pw string) (id int64, ok bool, err error) {
	u, err := users.Query(m.db).Where("email", strings.ToLower(email)).First(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	ok, err = password.Verify(ctx, cmp.Or(u.PasswordHash, dummyHash), pw)
	if err != nil || !ok || u.PasswordHash == "" {
		return 0, false, err
	}
	return u.ID, true, nil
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
