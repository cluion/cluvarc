// Package databasetest gives each test an empty database of its own, so tests, and the packages that go test runs at the same time, never share data.
package databasetest

import (
	"crypto/rand"
	"database/sql"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/database"
)

// URL returns a DSN like dsn for an empty database that only t uses and that is dropped when t ends; it keeps dsn's parameters.
// On PostgreSQL the database is a new schema in dsn's database, which the DSN selects with search_path.
// On MySQL it is a new database on dsn's server, named after dsn's database with a random suffix, such as app_test_k3x6q2m7a4bz for app_test, or cluvarc_t_k3x6q2m7a4bz when dsn names none.
// On SQLite it is a new file in t's temporary directory.
// dsn's user needs the right to create and drop schemas, or databases with those names, such as GRANT ALL ON `app\_test\_%`.* on MySQL.
// It connects with the driver that the test binary registered as pgx or postgres, or as mysql, such as through the app's own import.
//
// A test binary that is killed, such as by go test -timeout, leaves its schema or database behind.
// While no tests run, list them by name and drop each with DROP SCHEMA name CASCADE or DROP DATABASE name:
//
//	SELECT nspname FROM pg_namespace WHERE nspname ~ '^cluvarc_t_[a-z2-7]{12}$'; -- PostgreSQL
//	SHOW DATABASES WHERE `Database` REGEXP '^app_test_[a-z2-7]{12}$'; -- MySQL, for app_test
//
// Match with a regular expression, not LIKE, whose _ matches any character: 'cluvarc_t_%' also matches cluvarc_test.
func URL(t testing.TB, d *database.Dialect, dsn string) string {
	t.Helper()
	if dsn == "" && d != database.SQLite {
		t.Fatal("databasetest: the DSN is empty; skip the test when the test database's URL is not set")
	}
	switch d {
	case database.Postgres:
		u, err := url.Parse(dsn)
		// The error would print dsn, password included.
		if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
			t.Fatal("databasetest: a PostgreSQL DSN must be a postgres:// URL")
		}
		name := create(t, dsn, "SCHEMA", "cluvarc_t", "pgx", "postgres")
		q := u.Query()
		q.Set("search_path", name)
		u.RawQuery = q.Encode()
		return u.String()
	case database.MySQL:
		// The database name follows the last slash, as go-sql-driver/mysql reads it.
		i := strings.LastIndexByte(dsn, '/')
		if i < 0 {
			t.Fatal("databasetest: a MySQL DSN must have a slash before its database name, as in user:password@tcp(127.0.0.1:3306)/app_test")
		}
		base, params, ok := strings.Cut(dsn[i+1:], "?")
		if ok {
			params = "?" + params
		}
		if strings.ContainsFunc(base, notNameChar) {
			t.Fatalf("databasetest: the MySQL DSN's database name %q may hold only letters, digits and underscores, since the test databases are named after it", base)
		}
		if base == "" {
			base = "cluvarc_t"
		}
		// The server needs no database for the connection that creates one.
		name := create(t, dsn[:i+1]+params, "DATABASE", base, "mysql")
		return dsn[:i+1] + name + params
	case database.SQLite:
		file := filepath.Join(t.TempDir(), "test.db")
		if strings.HasPrefix(dsn, "file:") {
			file = "file:" + file
		}
		if _, params, ok := strings.Cut(dsn, "?"); ok {
			file += "?" + params
		}
		return file
	}
	t.Fatal("databasetest: URL requires one of database.Postgres, MySQL or SQLite")
	return ""
}

// notNameChar reports whether r cannot be in a database name that SQL takes without quotes.
func notNameChar(r rune) bool {
	return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '_')
}

// create makes a schema or database named prefix and a random suffix on dsn's server and drops it when t ends.
func create(t testing.TB, dsn, kind, prefix string, drivers ...string) string {
	t.Helper()
	i := slices.IndexFunc(drivers, func(name string) bool { return slices.Contains(sql.Drivers(), name) })
	if i < 0 {
		t.Fatalf("databasetest: no driver registered as %s; import the one the app uses", strings.Join(drivers, " or "))
	}
	admin, err := sql.Open(drivers[i], dsn)
	if err != nil {
		t.Fatalf("databasetest: open %s: %v", drivers[i], err)
	}
	name := prefix + "_" + strings.ToLower(rand.Text()[:12])
	if _, err := admin.ExecContext(t.Context(), "CREATE "+kind+" "+name); err != nil {
		admin.Close()
		t.Fatalf("databasetest: create %s: %v", strings.ToLower(kind), err)
	}
	drop := "DROP " + kind + " " + name
	if kind == "SCHEMA" {
		drop += " CASCADE" // MySQL drops a database's tables anyway
	}
	t.Cleanup(func() {
		// t.Context is canceled once cleanup starts.
		if _, err := admin.Exec(drop); err != nil {
			t.Errorf("databasetest: drop %s %s: %v", strings.ToLower(kind), name, err)
		}
		admin.Close()
	})
	return name
}
