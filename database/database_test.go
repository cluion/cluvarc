package database_test

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/internal/dbtest"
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
		err := db.Transaction(ctx, func(tx *database.Tx) error {
			v := sample{Name: "committed", Created: created}
			insert(t, tx, &v)
			_, err := samples.Find(ctx, tx, v.ID)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}

		err = db.Transaction(ctx, func(tx *database.Tx) error {
			insert(t, tx, &sample{Name: "rolled back", Created: created})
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
			db.Transaction(ctx, func(tx *database.Tx) error {
				insert(t, tx, &sample{Name: "panicked", Created: created})
				panic(errBoom)
			})
		}()

		// runtime.Goexit, as t.Fatal calls, must roll back too and give the connection back.
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			db.Transaction(ctx, func(tx *database.Tx) error {
				if err := samples.Insert(ctx, tx, &sample{Name: "exited", Created: created}); err != nil {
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
