package database_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/internal/dbtest"
)

var _ cluvarc.Lifecycle = (*database.DB)(nil)

type sample struct {
	ID      int64     `db:"id,pk"`
	Name    string    `db:"name"`
	Active  bool      `db:"active"`
	Score   float64   `db:"score"`
	Created time.Time `db:"created_at"`
	Data    []byte    `db:"data"`
	Note    *string   `db:"note"`
}

type setting struct {
	Name  string `db:"name,pk"`
	Value string `db:"value"`
}

type counter struct {
	ID uint64 `db:"id,pk"`
}

var (
	samples  = database.MustTable[sample]("samples")
	settings = database.MustTable[setting]("settings")
	counters = database.MustTable[counter]("counters")
)

var schema = map[string]string{
	"postgres": `
		CREATE TABLE samples (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL, active BOOLEAN NOT NULL, score DOUBLE PRECISION NOT NULL,
			created_at TIMESTAMPTZ NOT NULL, data BYTEA, note TEXT);
		CREATE TABLE settings (name VARCHAR(64) PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE counters (id BIGSERIAL PRIMARY KEY);`,
	"mysql": `
		CREATE TABLE samples (id BIGINT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(255) NOT NULL, active BOOLEAN NOT NULL, score DOUBLE NOT NULL,
			created_at DATETIME(6) NOT NULL, data BLOB, note TEXT);
		CREATE TABLE settings (name VARCHAR(64) PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE counters (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY);`,
	"sqlite": `
		CREATE TABLE samples (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, active BOOLEAN NOT NULL, score REAL NOT NULL,
			created_at DATETIME NOT NULL, data BLOB, note TEXT);
		CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE counters (id INTEGER PRIMARY KEY AUTOINCREMENT);`,
}

// run runs fn on every dialect against a fresh copy of the test schema.
func run(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		dbtest.Exec(t, db, schema[db.Dialect().Name()])
		fn(t, db)
	})
}

// created has microsecond precision, the finest that PostgreSQL and MySQL DATETIME(6) keep.
var created = time.Date(2026, 12, 5, 8, 30, 15, 123456000, time.UTC)

func assertSample(t *testing.T, got, want sample) {
	t.Helper()
	sameNote := (got.Note == nil) == (want.Note == nil) && (got.Note == nil || *got.Note == *want.Note)
	if got.ID != want.ID || got.Name != want.Name || got.Active != want.Active || got.Score != want.Score ||
		!got.Created.Equal(want.Created) || !bytes.Equal(got.Data, want.Data) || !sameNote {
		t.Fatalf("got %+v (note %v), want %+v (note %v)", got, deref(got.Note), want, deref(want.Note))
	}
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func insert(t *testing.T, db database.Executor, vs ...*sample) {
	t.Helper()
	for _, v := range vs {
		if err := samples.Insert(t.Context(), db, v); err != nil {
			t.Fatal(err)
		}
	}
}

func count(t *testing.T, q database.Query[sample]) int64 {
	t.Helper()
	n, err := q.Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCRUD(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		note := "hello"
		full := sample{Name: "full", Active: true, Score: 1.5, Created: created, Data: []byte{0, 1, 2, 255}, Note: &note}
		empty := sample{Name: "empty", Created: created}
		insert(t, db, &full, &empty)
		if full.ID == 0 || empty.ID == full.ID {
			t.Fatalf("generated keys = %d, %d", full.ID, empty.ID)
		}
		for _, want := range []sample{full, empty} {
			got, err := samples.Find(ctx, db, want.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertSample(t, got, want)
		}

		full.Name, full.Note, full.Data = "renamed", nil, nil
		if err := samples.Update(ctx, db, full); err != nil {
			t.Fatal(err)
		}
		got, err := samples.Find(ctx, db, full.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertSample(t, got, full)
		// MySQL reports zero affected rows when nothing changes; that is still a successful update.
		if err := samples.Update(ctx, db, full); err != nil {
			t.Fatalf("unchanged update: %v", err)
		}

		if err := samples.Delete(ctx, db, full.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := samples.Find(ctx, db, full.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Find after delete = %v, want sql.ErrNoRows", err)
		}
		if err := samples.Update(ctx, db, full); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Update of a missing row = %v, want sql.ErrNoRows", err)
		}
		if err := samples.Delete(ctx, db, full.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Delete of a missing row = %v, want sql.ErrNoRows", err)
		}
	})
}

func TestKeys(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		explicit := sample{ID: 100, Name: "explicit", Created: created}
		insert(t, db, &explicit)
		if got, err := samples.Find(ctx, db, 100); err != nil || got.Name != "explicit" {
			t.Fatalf("Find(100) = %+v, %v", got, err)
		}

		if err := settings.Insert(ctx, db, &setting{Name: "theme", Value: "dark"}); err != nil {
			t.Fatal(err)
		}
		if err := settings.Update(ctx, db, setting{Name: "theme", Value: "light"}); err != nil {
			t.Fatal(err)
		}
		if got, err := settings.Find(ctx, db, "theme"); err != nil || got.Value != "light" {
			t.Fatalf("Find(theme) = %+v, %v", got, err)
		}

		// A table with only a generated key inserts default values.
		var a, b counter
		if err := counters.Insert(ctx, db, &a); err != nil {
			t.Fatal(err)
		}
		if err := counters.Insert(ctx, db, &b); err != nil {
			t.Fatal(err)
		}
		if a.ID == 0 || b.ID <= a.ID {
			t.Fatalf("generated keys = %d, %d", a.ID, b.ID)
		}
	})
}

func TestQuery(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		note := "n"
		for i, name := range []string{"a", "b", "c", "d", "e"} {
			v := sample{Name: name, Score: float64(i + 1), Created: created}
			if i%2 == 0 {
				v.Note = &note
			}
			insert(t, db, &v)
		}
		names := func(q database.Query[sample]) []string {
			t.Helper()
			rows, err := q.All(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range rows {
				out = append(out, r.Name)
			}
			return out
		}
		q := samples.Query(db)
		pages := []struct {
			q    database.Query[sample]
			want []string
		}{
			{q.OrderBy("score", database.Desc).Limit(2), []string{"e", "d"}},
			{q.OrderBy("score", database.Asc).Limit(2).Offset(1), []string{"b", "c"}},
			{q.OrderBy("score", database.Asc).Offset(3), []string{"d", "e"}},
			{q.WhereIn("name", "a", "c", "z").OrderBy("name", database.Asc), []string{"a", "c"}},
			{q.WhereIn("name"), nil},
			{q.WhereIn("name", []string{"a", "c", "z"}).OrderBy("name", database.Asc), []string{"a", "c"}},
			{q.WhereIn("name", []string(nil)), nil},
			{q.WhereOp("name", database.Like, "b%"), []string{"b"}},
			{q.WhereOp("score", database.Gt, 2).WhereOp("score", database.Le, 4).OrderBy("score", database.Asc), []string{"c", "d"}},
		}
		for i, p := range pages {
			if got := names(p.q); !slices.Equal(got, p.want) {
				t.Errorf("query %d = %v, want %v", i, got, p.want)
			}
		}

		if n := count(t, q.WhereNull("note")); n != 2 {
			t.Errorf("WhereNull count = %d, want 2", n)
		}
		if n := count(t, q.WhereNotNull("note")); n != 3 {
			t.Errorf("WhereNotNull count = %d, want 3", n)
		}
		if ok, err := q.Where("name", "c").Exists(ctx); err != nil || !ok {
			t.Errorf("Exists(c) = %v, %v", ok, err)
		}
		if ok, err := q.Where("name", "z").Exists(ctx); err != nil || ok {
			t.Errorf("Exists(z) = %v, %v", ok, err)
		}
		if _, err := q.Where("name", "z").First(ctx); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("First(z) = %v, want sql.ErrNoRows", err)
		}

		n, err := q.WhereIn("name", "a", "b").Update(ctx, map[string]any{"score": 10, "active": true})
		if err != nil || n != 2 {
			t.Fatalf("Update = %d, %v; want 2", n, err)
		}
		if n := count(t, q.Where("score", 10).Where("active", true)); n != 2 {
			t.Errorf("updated rows = %d, want 2", n)
		}
		n, err = q.WhereOp("score", database.Lt, 10).Delete(ctx)
		if err != nil || n != 3 {
			t.Fatalf("Delete = %d, %v; want 3", n, err)
		}
		if n := count(t, q); n != 2 {
			t.Errorf("remaining rows = %d, want 2", n)
		}
	})
}

// labels scans like many JSON column types: json.Unmarshal merges into a map that already exists.
type labels map[string]string

func (l *labels) Scan(src any) error {
	switch v := src.(type) {
	case string:
		return json.Unmarshal([]byte(v), l)
	case []byte:
		return json.Unmarshal(v, l)
	}
	return fmt.Errorf("labels: cannot scan %T", src)
}

func (l labels) Value() (driver.Value, error) {
	b, err := json.Marshal(l)
	return string(b), err
}

type labeled struct {
	Name   string `db:"name,pk"`
	Labels labels `db:"value"`
}

func TestRowsDoNotShareScannedValues(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		table := database.MustTable[labeled]("settings")
		for _, v := range []labeled{{"a", labels{"x": "1"}}, {"b", labels{"y": "2"}}} {
			if err := table.Insert(ctx, db, &v); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := table.Query(db).OrderBy("name", database.Asc).All(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || !maps.Equal(rows[0].Labels, labels{"x": "1"}) || !maps.Equal(rows[1].Labels, labels{"y": "2"}) {
			t.Fatalf("rows = %+v; each row must scan into fresh values", rows)
		}
	})
}

func TestInjectionIsData(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		evil := []string{`x'); DROP TABLE samples; --`, `" OR 1=1 --`, "` OR 1=1 #", `\'; DELETE FROM samples; --`}
		for _, name := range evil {
			insert(t, db, &sample{Name: name, Created: created})
		}
		for _, name := range evil {
			got, err := samples.Query(db).Where("name", name).First(ctx)
			if err != nil || got.Name != name {
				t.Fatalf("lookup %q = %q, %v", name, got.Name, err)
			}
		}
		if _, err := samples.Query(db).Where("name = '' OR 1=1 --", 1).All(ctx); err == nil {
			t.Fatal("an injected column name must be rejected")
		}
		if n := count(t, samples.Query(db)); n != int64(len(evil)) {
			t.Fatalf("row count = %d, want %d; the table must be intact", n, len(evil))
		}
	})
}

var errBoom = errors.New("boom")

func TestTransaction(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		err := db.Transaction(ctx, func(ctx context.Context) error {
			v := sample{Name: "committed", Created: created}
			if err := samples.Insert(ctx, db, &v); err != nil {
				return err
			}
			_, err := samples.Find(ctx, db, v.ID)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}

		err = db.Transaction(ctx, func(ctx context.Context) error {
			if err := samples.Insert(ctx, db, &sample{Name: "rolled back", Created: created}); err != nil {
				return err
			}
			return errBoom
		})
		if !errors.Is(err, errBoom) {
			t.Fatalf("Transaction = %v, want errBoom", err)
		}

		func() {
			defer func() {
				if p := recover(); p != errBoom {
					t.Fatalf("recovered %v, want the panic to propagate", p)
				}
			}()
			db.Transaction(ctx, func(ctx context.Context) error {
				if err := samples.Insert(ctx, db, &sample{Name: "panicked", Created: created}); err != nil {
					t.Error(err)
				}
				panic(errBoom)
			})
		}()

		// runtime.Goexit, as t.Fatal calls, must roll back too and give the connection back.
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			db.Transaction(ctx, func(ctx context.Context) error {
				if err := samples.Insert(ctx, db, &sample{Name: "exited", Created: created}); err != nil {
					t.Error(err)
				}
				runtime.Goexit()
				return nil
			})
		}()
		<-exited
		if n := db.Stats().InUse; n != 0 {
			t.Fatalf("%d connections still in use after Goexit; the transaction was not rolled back", n)
		}

		rows, err := samples.Query(db).All(ctx)
		if err != nil || len(rows) != 1 || rows[0].Name != "committed" {
			t.Fatalf("rows = %+v, %v; want only the committed row", rows, err)
		}
	})
}

func TestTransactionUsesTheOneConnectionItHolds(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		// With one connection, a query that left the transaction would wait for the connection the transaction holds.
		db.SetMaxOpenConns(1)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := db.Transaction(ctx, func(ctx context.Context) error {
			if err := samples.Insert(ctx, db, &sample{Name: "inside", Created: created}); err != nil {
				return err
			}
			if n, err := samples.Query(db).Count(ctx); err != nil || n != 1 {
				return fmt.Errorf("count in the transaction = %d, %v", n, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		// After fn returns, its ctx no longer works, so a leak shows up as an error instead of writes outside the transaction.
		var leaked context.Context
		if err := db.Transaction(ctx, func(ctx context.Context) error { leaked = ctx; return nil }); err != nil {
			t.Fatal(err)
		}
		if err := samples.Insert(leaked, db, &sample{Name: "late", Created: created}); !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("insert with an ended transaction's ctx = %v, want sql.ErrTxDone", err)
		}
	})
}

func TestNestedTransactionsUseSavepoints(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		names := func(ctx context.Context) []string {
			rows, err := samples.Query(db).OrderBy("id", database.Asc).All(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range rows {
				out = append(out, r.Name)
			}
			return out
		}
		err := db.Transaction(ctx, func(ctx context.Context) error {
			insert := func(ctx context.Context, name string) error {
				return samples.Insert(ctx, db, &sample{Name: name, Created: created})
			}
			if err := insert(ctx, "outer"); err != nil {
				return err
			}
			if err := db.Transaction(ctx, func(ctx context.Context) error { return insert(ctx, "kept") }); err != nil {
				return err
			}
			err := db.Transaction(ctx, func(ctx context.Context) error {
				if err := insert(ctx, "nested"); err != nil {
					return err
				}
				return db.Transaction(ctx, func(ctx context.Context) error { return insert(ctx, "nested deeper") })
			})
			if err != nil {
				return err
			}
			err = db.Transaction(ctx, func(ctx context.Context) error {
				if err := insert(ctx, "failed"); err != nil {
					return err
				}
				return errBoom
			})
			if !errors.Is(err, errBoom) {
				return fmt.Errorf("inner Transaction = %v, want errBoom", err)
			}
			// A failed statement leaves a PostgreSQL transaction unusable until the savepoint is rolled back.
			err = db.Transaction(ctx, func(ctx context.Context) error {
				return samples.Insert(ctx, db, &sample{ID: 1, Name: "duplicate", Created: created})
			})
			if !database.IsUniqueViolation(err) {
				return fmt.Errorf("duplicate insert = %v, want a unique violation", err)
			}
			// A panic that the caller recovers undoes the savepoint's work and leaves the transaction usable.
			func() {
				defer func() { _ = recover() }()
				_ = db.Transaction(ctx, func(ctx context.Context) error {
					if err := insert(ctx, "panicked"); err != nil {
						return err
					}
					panic("boom")
				})
			}()
			if got := names(ctx); !slices.Equal(got, []string{"outer", "kept", "nested", "nested deeper"}) {
				return fmt.Errorf("rows inside = %v", got)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := names(ctx); !slices.Equal(got, []string{"outer", "kept", "nested", "nested deeper"}) {
			t.Fatalf("committed rows = %v", got)
		}
	})
}

func TestModuleLifecycle(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	if db.ID() != "framework.database" {
		t.Fatalf("ID = %q", db.ID())
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err == nil {
		t.Fatal("the pool should be closed after Stop")
	}

	// Nothing listens on port 1, so the connection is refused at once.
	sqlDB, err := sql.Open("pgx", "postgres://cluvarc@127.0.0.1:1/none?connect_timeout=5")
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := database.New(sqlDB, database.Postgres).Start(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "database: ping: ") {
		t.Fatalf("Start = %v, want a ping error", err)
	}
}

func TestFailedSavepointEndsTheTransaction(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		insert := func(ctx context.Context, name string) error {
			return samples.Insert(ctx, db, &sample{Name: name, Created: created})
		}
		// The outer function ignores the savepoint's error, then returns nil or the error of its next query.
		for _, returnsAfter := range []bool{false, true} {
			var after error
			err := db.Transaction(ctx, func(ctx context.Context) error {
				if err := insert(ctx, "before"); err != nil {
					return err
				}
				// Stands in for a MySQL deadlock, after which the server has rolled back the whole transaction.
				_ = db.Transaction(ctx, func(ctx context.Context) error {
					if _, err := db.ExecContext(ctx, "ROLLBACK"); err != nil {
						return err
					}
					return errBoom
				})
				after = insert(ctx, "after")
				if returnsAfter {
					return after
				}
				return nil
			})
			if !errors.Is(err, errBoom) {
				t.Fatalf("Transaction = %v, want the failed savepoint's cause", err)
			}
			if !errors.Is(after, sql.ErrTxDone) {
				t.Fatalf("insert after the failed savepoint = %v, want sql.ErrTxDone", after)
			}
			if rows, err := samples.Query(db).All(ctx); err != nil || len(rows) != 0 {
				t.Fatalf("rows = %+v, %v; want none committed", rows, err)
			}
		}
	})
}

func TestRetriesTransactionsThatLoseADeadlock(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		dbtest.Exec(t, db, "CREATE TABLE dl_counters (id BIGINT PRIMARY KEY, n BIGINT NOT NULL)")
		dbtest.Exec(t, db, "INSERT INTO dl_counters (id, n) VALUES (1, 0)")
		if err := db.Transaction(ctx, func(context.Context) error { return nil }, database.MaxAttempts(0)); err == nil {
			t.Fatal("MaxAttempts(0) was accepted")
		}
		// Both transactions read the row under a shared lock, then update it, so neither can go on until the other gives way.
		read := "SELECT n FROM dl_counters WHERE id = 1"
		if db.Dialect() != database.SQLite {
			read += " FOR SHARE"
		}
		for _, attempts := range []int{1, 2} {
			dbtest.Exec(t, db, "UPDATE dl_counters SET n = 0")
			var read2, done sync.WaitGroup
			read2.Add(2)
			errs, runs := make([]error, 2), make([]int, 2)
			for i := range 2 {
				done.Go(func() {
					errs[i] = db.Transaction(ctx, func(ctx context.Context) error {
						runs[i]++
						var n int64
						err := db.QueryRowContext(ctx, read).Scan(&n)
						if runs[i] == 1 {
							read2.Done()
							read2.Wait()
						}
						if err != nil {
							return err
						}
						_, err = db.ExecContext(ctx, "UPDATE dl_counters SET n = n + 1 WHERE id = 1")
						return err
					}, database.MaxAttempts(attempts))
				})
			}
			done.Wait()
			var n int64
			if err := db.QueryRowContext(ctx, "SELECT n FROM dl_counters WHERE id = 1").Scan(&n); err != nil {
				t.Fatal(err)
			}
			failed := slices.DeleteFunc(slices.Clone(errs), func(err error) bool { return err == nil })
			switch attempts {
			case 1:
				if len(failed) != 1 || !database.IsRetryable(failed[0]) || n != 1 {
					t.Fatalf("without retries: errors %v, n = %d; want one retryable error and n = 1", errs, n)
				}
			case 2:
				if len(failed) != 0 || n != 2 || runs[0]+runs[1] != 3 {
					t.Fatalf("with 2 attempts: errors %v, runs %v, n = %d; want no errors, 3 runs and n = 2", errs, runs, n)
				}
			}
		}
	})
}

// On MySQL, a deadlock ends the whole transaction, so a function that carries on after it must not commit its later queries one by one.
func TestDeadlockEndsAMySQLTransaction(t *testing.T) {
	db := dbtest.Open(t, database.MySQL)
	ctx := t.Context()
	dbtest.Exec(t, db, "CREATE TABLE dl_accounts (id BIGINT PRIMARY KEY, v BIGINT NOT NULL)")
	dbtest.Exec(t, db, "CREATE TABLE dl_notes (id BIGINT AUTO_INCREMENT PRIMARY KEY, n BIGINT)")
	lockRow2 := map[string]func(ctx context.Context) error{
		"exec": func(ctx context.Context) error {
			_, err := db.ExecContext(ctx, "UPDATE dl_accounts SET v = v + 1 WHERE id = 2")
			return err
		},
		"query": func(ctx context.Context) error {
			rows, err := db.QueryContext(ctx, "SELECT v FROM dl_accounts WHERE id = 2 FOR UPDATE")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		},
		"query row": func(ctx context.Context) error {
			var v int64
			return db.QueryRowContext(ctx, "SELECT v FROM dl_accounts WHERE id = 2 FOR UPDATE").Scan(&v)
		},
	}
	for name, lock := range lockRow2 {
		t.Run(name, func(t *testing.T) {
			dbtest.Exec(t, db, "DELETE FROM dl_accounts")
			dbtest.Exec(t, db, "DELETE FROM dl_notes")
			dbtest.Exec(t, db, "INSERT INTO dl_accounts VALUES (1, 0), (2, 0)")
			// The other transaction changes more rows, so InnoDB picks ours to roll back.
			other, err := db.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback()
			for range 20 {
				if _, err := other.Exec("INSERT INTO dl_notes (n) VALUES (0)"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := other.Exec("UPDATE dl_accounts SET v = v + 1 WHERE id = 2"); err != nil {
				t.Fatal(err)
			}
			var deadlock, after error
			var wg sync.WaitGroup
			committed := false
			err = db.Transaction(ctx, func(ctx context.Context) error {
				if _, err := db.ExecContext(ctx, "UPDATE dl_accounts SET v = v + 1 WHERE id = 1"); err != nil {
					return err
				}
				// Once this transaction waits for row 2, the other one asks for row 1.
				wg.Go(func() {
					time.Sleep(300 * time.Millisecond)
					other.Exec("UPDATE dl_accounts SET v = v + 1 WHERE id = 1")
				})
				deadlock = lock(ctx)
				_, after = db.ExecContext(ctx, "INSERT INTO dl_notes (n) VALUES (1)")
				db.AfterCommit(ctx, func(context.Context) { committed = true })
				return nil
			})
			wg.Wait()
			if !database.IsRetryable(deadlock) {
				t.Fatalf("the query waiting for row 2 = %v, want a deadlock", deadlock)
			}
			if !database.IsRetryable(err) || !errors.Is(after, sql.ErrTxDone) || committed {
				t.Fatalf("Transaction = %v, the insert after the deadlock = %v, AfterCommit ran: %v; want the deadlock, sql.ErrTxDone and no AfterCommit", err, after, committed)
			}
			var notes int
			if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM dl_notes WHERE n = 1").Scan(&notes); err != nil || notes != 0 {
				t.Fatalf("notes = %d, %v; want none committed", notes, err)
			}
		})
	}
}

func TestTransactionIsolation(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		dbtest.Exec(t, db, "CREATE TABLE iso_counters (id BIGINT PRIMARY KEY, n BIGINT NOT NULL)")
		dbtest.Exec(t, db, "INSERT INTO iso_counters (id, n) VALUES (1, 0)")
		// rereads reports whether a transaction sees a change that another connection commits between two reads of the row.
		rereads := func(opts ...database.TxOption) bool {
			t.Helper()
			var first, second int64
			err := db.Transaction(ctx, func(ctx context.Context) error {
				if err := db.QueryRowContext(ctx, "SELECT n FROM iso_counters WHERE id = 1").Scan(&first); err != nil {
					return err
				}
				if _, err := db.DB.ExecContext(ctx, "UPDATE iso_counters SET n = n + 1 WHERE id = 1"); err != nil {
					return err
				}
				return db.QueryRowContext(ctx, "SELECT n FROM iso_counters WHERE id = 1").Scan(&second)
			}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			return second != first
		}
		// SQLite ignores the level, and its readers keep writers from committing, so only the options are checked there.
		if db.Dialect() != database.SQLite {
			// PostgreSQL defaults to read committed, MySQL to repeatable read.
			if got, want := rereads(), db.Dialect() == database.Postgres; got != want {
				t.Errorf("default level sees the change = %v, want %v", got, want)
			}
			if !rereads(database.Isolation(sql.LevelReadCommitted)) {
				t.Error("read committed does not see a committed change")
			}
			if rereads(database.Isolation(sql.LevelRepeatableRead)) {
				t.Error("repeatable read sees a change committed after its first read")
			}
		}

		nop := func(context.Context) error { return nil }
		err := db.Transaction(ctx, func(ctx context.Context) error {
			if err := db.Transaction(ctx, nop, database.Isolation(sql.LevelSerializable)); err != nil {
				return fmt.Errorf("nested at the same level: %w", err)
			}
			if err := db.Transaction(ctx, nop); err != nil {
				return fmt.Errorf("nested without a level: %w", err)
			}
			if err := db.Transaction(ctx, nop, database.Isolation(sql.LevelReadCommitted)); err == nil {
				return errors.New("a nested Transaction changed the isolation level")
			}
			return nil
		}, database.Isolation(sql.LevelSerializable))
		if err != nil {
			t.Fatal(err)
		}
		ran := false
		if err := db.Transaction(ctx, func(context.Context) error { ran = true; return nil }, database.Isolation(sql.LevelLinearizable)); err == nil || ran {
			t.Fatalf("an unsupported level = %v, fn ran %v; want an error before fn runs", err, ran)
		}
	})
}

func TestAfterCommit(t *testing.T) {
	run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		var ran []string
		// add records the function's name and the rows it sees; Count fails if fn's ctx still carries the ended transaction.
		add := func(ctx context.Context, name string) {
			db.AfterCommit(ctx, func(ctx context.Context) {
				n, err := samples.Query(db).Count(ctx)
				if err != nil {
					t.Errorf("%s: %v", name, err)
				}
				ran = append(ran, fmt.Sprintf("%s:%d", name, n))
			})
		}
		add(ctx, "no transaction")

		err := db.Transaction(ctx, func(ctx context.Context) error {
			if err := samples.Insert(ctx, db, &sample{Name: "saved", Created: created}); err != nil {
				return err
			}
			add(ctx, "outer")
			if err := db.Transaction(ctx, func(ctx context.Context) error { add(ctx, "released"); return nil }); err != nil {
				return err
			}
			if err := db.Transaction(ctx, func(ctx context.Context) error { add(ctx, "rolled back"); return errBoom }); !errors.Is(err, errBoom) {
				return fmt.Errorf("nested = %v, want errBoom", err)
			}
			if len(ran) != 1 {
				return fmt.Errorf("ran %v before the commit", ran)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Transaction(ctx, func(ctx context.Context) error { add(ctx, "failed"); return errBoom }); !errors.Is(err, errBoom) {
			t.Fatalf("Transaction = %v, want errBoom", err)
		}
		attempts := 0
		err = db.Transaction(ctx, func(ctx context.Context) error {
			attempts++
			add(ctx, fmt.Sprint("attempt ", attempts))
			if attempts == 1 {
				return sqlStateError("40001")
			}
			return nil
		}, database.MaxAttempts(2))
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"no transaction:0", "outer:1", "released:1", "attempt 2:1"}; !slices.Equal(ran, want) {
			t.Fatalf("ran %v, want %v", ran, want)
		}
	})
}
