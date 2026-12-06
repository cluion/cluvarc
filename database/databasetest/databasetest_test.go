package databasetest_test

import (
	"database/sql"
	"strings"
	"testing"

	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/database/databasetest"
	"go.cluion.com/cluvarc/internal/dbtest"
)

var drivers = map[*database.Dialect]string{database.Postgres: "pgx", database.MySQL: "mysql", database.SQLite: "sqlite"}

func TestURL(t *testing.T) {
	for _, d := range dbtest.Dialects {
		t.Run(d.Name(), func(t *testing.T) {
			base := dbtest.DSN(t, d)
			open := func(t *testing.T, dsn string) *sql.DB {
				db, err := sql.Open(drivers[d], dsn)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				return db
			}
			var first string
			t.Run("in use", func(t *testing.T) {
				first = databasetest.URL(t, d, base)
				second := databasetest.URL(t, d, base)
				_, params, _ := strings.Cut(base, "?")
				for p := range strings.SplitSeq(params, "&") {
					if !strings.Contains(first, p) {
						t.Errorf("URL lost the parameter %s", p)
					}
				}
				if _, err := open(t, first).Exec("CREATE TABLE dt_items (id INT)"); err != nil {
					t.Fatal(err)
				}
				if _, err := open(t, second).Exec("SELECT * FROM dt_items"); err == nil {
					t.Fatal("a table of one URL's database is visible in another's")
				}
			})
			// The subtest's cleanup dropped its databases.
			if _, err := open(t, first).Exec("SELECT * FROM dt_items"); err == nil {
				t.Fatal("the database was not dropped when its test ended")
			}
		})
	}
}
