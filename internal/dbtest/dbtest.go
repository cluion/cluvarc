// Package dbtest opens isolated databases for integration tests.
// SQLite always runs; PostgreSQL and MySQL run when CLUVARC_TEST_POSTGRES_DSN and CLUVARC_TEST_MYSQL_DSN are set, see compose.test.yaml.
// Each test gets its own PostgreSQL schema or MySQL database named cluvarc_t_*, so the DSN user needs rights to create and drop them.
// Set CLUVARC_TEST_REQUIRE_DATABASES=1 to fail instead of skip when a DSN is missing, as CI should.
package dbtest

import (
	"database/sql"
	"os"
	"testing"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/databasetest"
)

// Dialects lists every supported dialect in test order.
var Dialects = []*database.Dialect{database.Postgres, database.MySQL, database.SQLite}

// Run runs fn as a subtest for each dialect, each with its own empty database.
func Run(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	t.Helper()
	for _, d := range Dialects {
		t.Run(d.Name(), func(t *testing.T) { fn(t, Open(t, d)) })
	}
}

// Open returns an empty database for d that is dropped when the test ends.
func Open(t testing.TB, d *database.Dialect) *database.DB {
	t.Helper()
	url := databasetest.URL(t, d, DSN(t, d))
	var db *sql.DB
	switch d {
	case database.Postgres:
		db = open(t, "pgx", url)
	case database.MySQL:
		cfg, err := mysql.ParseDSN(url)
		if err != nil {
			t.Fatalf("parse CLUVARC_TEST_MYSQL_DSN: %v", err)
		}
		cfg.ParseTime = true
		cfg.MultiStatements = true
		db = open(t, "mysql", cfg.FormatDSN())
	default:
		db = open(t, "sqlite", url)
	}
	t.Cleanup(func() { db.Close() })
	return database.New(db, d)
}

// DSN returns the DSN of the server that tests of d use, which URL makes a database of their own on.
func DSN(t testing.TB, d *database.Dialect) string {
	t.Helper()
	switch d {
	case database.Postgres:
		return dsn(t, "CLUVARC_TEST_POSTGRES_DSN")
	case database.MySQL:
		return dsn(t, "CLUVARC_TEST_MYSQL_DSN")
	}
	return "file:test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
}

// Exec runs setup SQL and fails the test on error.
func Exec(t testing.TB, db *database.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func dsn(t testing.TB, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		msg := key + " is not set; start compose.test.yaml and export it to run these tests"
		if os.Getenv("CLUVARC_TEST_REQUIRE_DATABASES") == "1" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	return v
}

func open(t testing.TB, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	return db
}
