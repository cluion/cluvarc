// Package dbtest opens isolated databases for integration tests.
// SQLite always runs; PostgreSQL and MySQL run when CLUVARC_TEST_POSTGRES_DSN and CLUVARC_TEST_MYSQL_DSN are set, see compose.test.yaml.
// Each test gets its own PostgreSQL schema or MySQL database named cluvarc_t_*, so the DSN user needs rights to create and drop them.
// Set CLUVARC_TEST_REQUIRE_DATABASES=1 to fail instead of skip when a DSN is missing, as CI should.
package dbtest

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"go.cluion.com/cluvarc/database"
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
	var db *sql.DB
	switch d {
	case database.Postgres:
		db = openPostgres(t, dsn(t, "CLUVARC_TEST_POSTGRES_DSN"))
	case database.MySQL:
		db = openMySQL(t, dsn(t, "CLUVARC_TEST_MYSQL_DSN"))
	default:
		db = open(t, "sqlite", "file:"+filepath.Join(t.TempDir(), "test.db")+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	}
	t.Cleanup(func() { db.Close() })
	return database.New(db, d)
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

func uniqueName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "cluvarc_t_" + hex.EncodeToString(b)
}

// openPostgres creates a schema for the test and points search_path at it.
func openPostgres(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	admin := open(t, "pgx", dsn)
	schema := uniqueName()
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
		admin.Close()
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("CLUVARC_TEST_POSTGRES_DSN must be a postgres:// URL: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return open(t, "pgx", u.String())
}

// openMySQL creates a database for the test; the DSN user needs CREATE and DROP privileges.
func openMySQL(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	admin := open(t, "mysql", dsn)
	name := uniqueName()
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
		admin.Close()
	})
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse CLUVARC_TEST_MYSQL_DSN: %v", err)
	}
	cfg.DBName = name
	cfg.ParseTime = true
	cfg.MultiStatements = true
	return open(t, "mysql", cfg.FormatDSN())
}
