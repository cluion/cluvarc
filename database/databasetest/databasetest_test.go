package databasetest_test

import (
	"database/sql"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/databasetest"
	"github.com/cluion/cluvarc/internal/dbtest"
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

// fatalTB records the message of Fatalf and stops the goroutine, as testing.T does.
type fatalTB struct {
	testing.TB
	msg string
}

func (f *fatalTB) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// MySQL test databases are named after the DSN's database, so that a user allowed only such names can create them.
func TestMySQLDatabaseNames(t *testing.T) {
	dsn := dbtest.DSN(t, database.MySQL)
	i := strings.LastIndexByte(dsn, '/')
	_, params, _ := strings.Cut(dsn[i+1:], "?")
	server := dsn[:i+1]
	for _, tt := range []struct{ database, prefix string }{{"app_test", "app_test_"}, {"", "cluvarc_t_"}} {
		u := databasetest.URL(t, database.MySQL, server+tt.database+"?"+params)
		name, _, _ := strings.Cut(u[strings.LastIndexByte(u, '/')+1:], "?")
		if !strings.HasPrefix(name, tt.prefix) || len(name) != len(tt.prefix)+12 {
			t.Errorf("database for a DSN naming %q = %q, want %s and 12 random characters", tt.database, name, tt.prefix)
		}
		db, err := sql.Open("mysql", u)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Ping(); err != nil {
			t.Errorf("ping %s: %v", name, err)
		}
		db.Close()
	}
	f := &fatalTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		databasetest.URL(f, database.MySQL, server+"app-test?"+params)
	}()
	<-done
	if !strings.Contains(f.msg, `database name "app-test" may hold only letters, digits and underscores`) {
		t.Errorf("URL with a database name that needs quotes failed with %q", f.msg)
	}
}
