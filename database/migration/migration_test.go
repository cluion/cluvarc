package migration_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
)

// source builds a module source from file name and content pairs in a migrations directory.
func source(module cluvarc.ModuleID, files ...string) migration.Source {
	fsys := fstest.MapFS{}
	for i := 0; i < len(files); i += 2 {
		fsys["migrations/"+files[i]] = &fstest.MapFile{Data: []byte(files[i+1])}
	}
	return migration.Source{Module: module, FS: fsys, Dir: "migrations"}
}

var (
	users = source("user",
		"20261205090000_create_users.up.sql", "CREATE TABLE users (id INTEGER PRIMARY KEY, name VARCHAR(100) NOT NULL);\nCREATE INDEX users_name ON users (name);",
		"20261205090000_create_users.down.sql", "DROP TABLE users;",
		"20261205090100_add_user_email.up.sql", "ALTER TABLE users ADD COLUMN email VARCHAR(255);",
		"20261205090100_add_user_email.down.sql", "ALTER TABLE users DROP COLUMN email;",
	)
	orders = source("order",
		"20261205090000_create_orders.up.sql", "CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL);",
		"20261205090000_create_orders.down.sql", "DROP TABLE orders;",
	)
)

func newMigrator(t *testing.T, db *database.DB, sources ...migration.Source) *migration.Migrator {
	t.Helper()
	m, err := migration.New(db, sources...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// describe renders statuses as "module version_name state" for comparison.
func describe(ss []migration.Status) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = fmt.Sprintf("%s %s", s, s.State)
	}
	return out
}

func expect(t *testing.T, what string, got []migration.Status, err error, want ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !slices.Equal(describe(got), want) {
		t.Fatalf("%s =\n%s\nwant\n%s", what, strings.Join(describe(got), "\n"), strings.Join(want, "\n"))
	}
}

func expectError(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s error = %v, want containing %q", what, err, want)
	}
}

func tableExists(db *database.DB, name string) bool {
	_, err := db.Exec("SELECT 1 FROM " + name + " WHERE 1 = 0")
	return err == nil
}

func TestUpAndRollback(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		m := newMigrator(t, db, users, orders)
		st, err := m.Status(ctx)
		expect(t, "Status", st, err,
			"user 20261205090000_create_users pending",
			"user 20261205090100_add_user_email pending",
			"order 20261205090000_create_orders pending")

		done, err := m.Up(ctx)
		expect(t, "Up", done, err,
			"user 20261205090000_create_users applied",
			"user 20261205090100_add_user_email applied",
			"order 20261205090000_create_orders applied")
		done, err = m.Up(ctx)
		expect(t, "second Up", done, err)
		dbtest.Exec(t, db, "INSERT INTO users (id, name, email) VALUES (1, 'a', 'a@example.com')")
		st, err = m.Status(ctx)
		if err != nil || len(st) != 3 || st[0].AppliedAt.IsZero() || time.Since(st[0].AppliedAt) > time.Hour {
			t.Fatalf("Status = %+v, %v; want applied times", st, err)
		}

		_, err = m.Rollback(ctx, "user", 1)
		expectError(t, "Rollback before a later module", err, "module order comes after user")
		done, err = m.Rollback(ctx, "order", 1)
		expect(t, "Rollback order", done, err, "order 20261205090000_create_orders pending")
		_, err = m.Rollback(ctx, "user", 3)
		expectError(t, "Rollback too many", err, "has 2 applied migrations")
		done, err = m.Rollback(ctx, "user", 2)
		expect(t, "Rollback user", done, err,
			"user 20261205090100_add_user_email pending",
			"user 20261205090000_create_users pending")
		if tableExists(db, "users") || tableExists(db, "orders") {
			t.Fatal("tables should be dropped after rolling everything back")
		}

		_, err = m.UpModule(ctx, "order")
		expectError(t, "UpModule before an earlier module", err, "must run before module order")
		done, err = m.UpModule(ctx, "user")
		expect(t, "UpModule user", done, err,
			"user 20261205090000_create_users applied",
			"user 20261205090100_add_user_email applied")
		done, err = m.UpModule(ctx, "order")
		expect(t, "UpModule order", done, err, "order 20261205090000_create_orders applied")
	})
}

func TestFailedMigration(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		m := newMigrator(t, db, source("user",
			"20261205090000_create_users.up.sql", "CREATE TABLE users (id INTEGER PRIMARY KEY);",
			"20261205090100_broken.up.sql", "CREATE TABLE half (id INTEGER PRIMARY KEY);\nINSERT INTO missing_table VALUES (1);",
		))
		done, err := m.Up(t.Context())
		expectError(t, "Up", err, "apply user 20261205090100_broken")
		if len(done) != 1 {
			t.Fatalf("Up applied %v, want only the first migration", describe(done))
		}
		st, serr := m.Status(t.Context())
		expect(t, "Status", st, serr,
			"user 20261205090000_create_users applied",
			"user 20261205090100_broken pending")
		if db.Dialect().TransactionalDDL() {
			if tableExists(db, "half") {
				t.Fatal("a failed migration must be rolled back")
			}
			return
		}
		expectError(t, "Up", err, "part of the script may have run")
		if !tableExists(db, "half") {
			t.Fatal("MySQL keeps the DDL that ran before the failure; the test expects it")
		}
	})
}

func TestRefusesAnomalies(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	ctx := t.Context()
	const v1, v2 = "20261205090000_create_users.up.sql", "20261205090200_create_posts.up.sql"
	create := map[string]string{v1: "CREATE TABLE users (id INTEGER PRIMARY KEY);", v2: "CREATE TABLE posts (id INTEGER PRIMARY KEY);"}
	if _, err := newMigrator(t, db, source("user", v1, create[v1], v2, create[v2])).Up(ctx); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		sources []migration.Source
		state   string
		hint    string
	}{
		{"modified", []migration.Source{source("user", v1, create[v1]+" -- edited", v2, create[v2])},
			"user 20261205090000_create_users modified", "restore it and add a new migration"},
		{"deleted", []migration.Source{source("user", v2, create[v2])},
			"user 20261205090000_create_users missing", "restore the file"},
		{"out of order", []migration.Source{source("user", v1, create[v1], v2, create[v2], "20261205090100_create_late.up.sql", "CREATE TABLE late (id INTEGER);")},
			"user 20261205090100_create_late out-of-order", "give it a newer timestamp"},
		{"module removed", []migration.Source{source("blog", "20261205090000_create_blog.up.sql", "CREATE TABLE blog (id INTEGER);")},
			"user 20261205090200_create_posts missing", "restore the file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMigrator(t, db, tt.sources...)
			st, err := m.Status(ctx)
			if err != nil || !slices.Contains(describe(st), tt.state) {
				t.Fatalf("Status = %v, %v; want it to list %q", describe(st), err, tt.state)
			}
			_, err = m.Up(ctx)
			expectError(t, "Up", err, "refusing to run")
			expectError(t, "Up", err, tt.hint)
			module := tt.sources[0].Module
			_, err = m.Rollback(ctx, module, 1)
			expectError(t, "Rollback", err, "refusing to run")
			if tableExists(db, "late") || tableExists(db, "blog") {
				t.Fatal("a refused run must not change the database")
			}
		})
	}
}

func TestUpRefusesCommentOnlyMigrations(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	m := newMigrator(t, db, users, source("order",
		"20261205090000_create_orders.up.sql", "-- Write the SQL that applies create_orders.\n\n",
		"20261205090000_create_orders.down.sql", "-- Write the SQL that reverts create_orders.\n",
	))
	_, err := m.Up(t.Context())
	expectError(t, "Up", err, "order 20261205090000_create_orders has no SQL statements")
	if tableExists(db, "users") {
		t.Fatal("Up applied migrations before refusing")
	}
}

func TestRollbackNeedsDownFile(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	m := newMigrator(t, db, source("user", "20261205090000_create_users.up.sql", "CREATE TABLE users (id INTEGER PRIMARY KEY);"))
	if _, err := m.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := m.Rollback(t.Context(), "user", 1)
	expectError(t, "Rollback", err, "has no down file")
	if !tableExists(db, "users") {
		t.Fatal("the table must stay when rollback is refused")
	}
	_, err = m.Rollback(t.Context(), "user", 0)
	expectError(t, "Rollback 0", err, "steps must be at least 1")
	_, err = m.UpModule(t.Context(), "nope")
	expectError(t, "UpModule", err, "unknown module nope")
}

func TestConcurrentUpRunsEachMigrationOnce(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		if db.Dialect() == database.SQLite {
			t.Skip("SQLite has no migration lock")
		}
		var files []string
		for i := range 5 {
			files = append(files, fmt.Sprintf("2026120509000%d_create_t%d.up.sql", i, i), fmt.Sprintf("CREATE TABLE t%d (id INTEGER);", i))
		}
		migrators := make([]*migration.Migrator, 4)
		for i := range migrators {
			migrators[i] = newMigrator(t, db, source("user", files...))
		}
		// A lock that is never released would block the other migrators until this deadline.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		applied := make([]int, len(migrators))
		errs := make([]error, len(migrators))
		var wg sync.WaitGroup
		for i, m := range migrators {
			wg.Go(func() {
				done, err := m.Up(ctx)
				applied[i], errs[i] = len(done), err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, n := range applied {
			total += n
		}
		if total != 5 {
			t.Fatalf("applied %v migrations in total, want each of the 5 exactly once", applied)
		}
	})
}

func TestNewErrors(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	up := func(name string) migration.Source { return source("user", name, "SELECT 1;") }
	tests := []struct {
		name    string
		sources []migration.Source
		want    string
	}{
		{"no timestamp", []migration.Source{up("create_users.up.sql")}, "name must look like"},
		{"short timestamp", []migration.Source{up("2026120509000_create_users.up.sql")}, "name must look like"},
		{"uppercase name", []migration.Source{up("20261205090000_CreateUsers.up.sql")}, "name must look like"},
		{"impossible date", []migration.Source{up("20261340090000_create_users.up.sql")}, "not a valid timestamp"},
		{"empty file", []migration.Source{source("user", "20261205090000_create_users.up.sql", " \n")}, "file is empty"},
		{"version twice", []migration.Source{source("user", "20261205090000_a.up.sql", "SELECT 1;", "20261205090000_b.up.sql", "SELECT 1;")}, "is used by both a and b"},
		{"down only", []migration.Source{source("user", "20261205090000_a.down.sql", "SELECT 1;")}, "has no up file"},
		{"no module", []migration.Source{{FS: fstest.MapFS{}}}, "needs a Module and an FS"},
		{"no FS", []migration.Source{{Module: "user"}}, "needs a Module and an FS"},
		{"module twice", []migration.Source{up("20261205090000_a.up.sql"), up("20261205090100_b.up.sql")}, "module user has two sources"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := migration.New(db, tt.sources...)
			expectError(t, "New", err, tt.want)
		})
	}
	if _, err := migration.New(db, migration.Source{Module: "user", FS: fstest.MapFS{}, Dir: "missing"}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing directory error = %v, want fs.ErrNotExist", err)
	}
	if _, err := migration.New(nil); err == nil {
		t.Fatal("New should require a database")
	}
}

func TestNewIgnoresOtherFiles(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	src := source("user",
		"20261205090000_create_users.up.sql", "CREATE TABLE users (id INTEGER PRIMARY KEY);",
		"README.md", "notes",
		"archive/20250101000000_old.up.sql", "SELECT 1;",
	)
	st, err := newMigrator(t, db, src).Status(t.Context())
	expect(t, "Status", st, err, "user 20261205090000_create_users pending")
}
