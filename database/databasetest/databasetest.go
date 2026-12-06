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

	"go.cluion.com/cluvarc/database"
)

// URL returns a DSN like dsn for an empty database that only t uses and that is dropped when t ends; it keeps dsn's parameters.
// On PostgreSQL the database is a new schema in dsn's database, which the DSN selects with search_path.
// On MySQL it is a new database on dsn's server, and on SQLite a new file in t's temporary directory.
// dsn's user needs the right to create and drop schemas or databases.
// It connects with the driver that the test binary registered as pgx or postgres, or as mysql, such as through the app's own import.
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
		name := create(t, dsn, "SCHEMA", "pgx", "postgres")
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
		params := ""
		if j := strings.IndexByte(dsn[i:], '?'); j >= 0 {
			params = dsn[i+j:]
		}
		// The server needs no database for the connection that creates one.
		name := create(t, dsn[:i+1]+params, "DATABASE", "mysql")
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

// create makes a schema or database with a random name on dsn's server and drops it when t ends.
func create(t testing.TB, dsn, kind string, drivers ...string) string {
	t.Helper()
	i := slices.IndexFunc(drivers, func(name string) bool { return slices.Contains(sql.Drivers(), name) })
	if i < 0 {
		t.Fatalf("databasetest: no driver registered as %s; import the one the app uses", strings.Join(drivers, " or "))
	}
	admin, err := sql.Open(drivers[i], dsn)
	if err != nil {
		t.Fatalf("databasetest: open %s: %v", drivers[i], err)
	}
	name := "cluvarc_t_" + strings.ToLower(rand.Text()[:12])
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
