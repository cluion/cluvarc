package database_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/internal/dbtest"
)

type item struct {
	ID        int64     `db:"id,pk"`
	SKU       string    `db:"sku"`
	Qty       int64     `db:"qty"`
	Status    string    `db:"status,default"`
	CreatedAt time.Time `db:"created_at,default"`
}

type cartLine struct {
	Cart int64 `db:"cart_id"`
	Item int64 `db:"item_id"`
	Qty  int64 `db:"qty"`
}

var (
	items     = database.MustTable[item]("items")
	cartLines = database.MustTable[cartLine]("cart_lines")
)

func runWrites(t *testing.T, fn func(t *testing.T, db *database.DB)) {
	schema := map[*database.Dialect]string{
		database.Postgres: `CREATE TABLE items (id BIGSERIAL PRIMARY KEY, sku VARCHAR(32) NOT NULL UNIQUE, qty BIGINT NOT NULL,
			status VARCHAR(16) NOT NULL DEFAULT 'new', created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP);
			CREATE TABLE cart_lines (cart_id BIGINT NOT NULL, item_id BIGINT NOT NULL, qty BIGINT NOT NULL, PRIMARY KEY (cart_id, item_id));`,
		database.MySQL: `CREATE TABLE items (id BIGINT AUTO_INCREMENT PRIMARY KEY, sku VARCHAR(32) NOT NULL UNIQUE, qty BIGINT NOT NULL,
			status VARCHAR(16) NOT NULL DEFAULT 'new', created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6));
			CREATE TABLE cart_lines (cart_id BIGINT NOT NULL, item_id BIGINT NOT NULL, qty BIGINT NOT NULL, PRIMARY KEY (cart_id, item_id));`,
		database.SQLite: `CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, sku TEXT NOT NULL UNIQUE, qty INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'new', created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP);
			CREATE TABLE cart_lines (cart_id INTEGER NOT NULL, item_id INTEGER NOT NULL, qty INTEGER NOT NULL, PRIMARY KEY (cart_id, item_id));`,
	}
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		dbtest.Exec(t, db, schema[db.Dialect()])
		fn(t, db)
	})
}

// stored fails the test unless v is what the table holds for its key.
func stored(t *testing.T, db *database.DB, v item) {
	t.Helper()
	got, err := items.Find(t.Context(), db, v.ID)
	if err != nil || got.SKU != v.SKU || got.Qty != v.Qty || got.Status != v.Status || !got.CreatedAt.Equal(v.CreatedAt) {
		t.Fatalf("stored %+v, %v; want %+v", got, err, v)
	}
}

func TestDefaultColumns(t *testing.T) {
	runWrites(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		a := item{SKU: "a", Qty: 1}
		if err := items.Insert(ctx, db, &a); err != nil {
			t.Fatal(err)
		}
		if a.ID == 0 || a.Status != "new" || a.CreatedAt.IsZero() {
			t.Fatalf("inserted %+v; want the generated key and the defaults read back", a)
		}
		stored(t, db, a)
		created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		b := item{SKU: "b", Qty: 1, Status: "held", CreatedAt: created}
		if err := items.Insert(ctx, db, &b); err != nil {
			t.Fatal(err)
		}
		stored(t, db, b)
	})
}

func TestUpsert(t *testing.T) {
	runWrites(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		first := item{SKU: "a", Qty: 1}
		if err := items.Insert(ctx, db, &first); err != nil {
			t.Fatal(err)
		}
		// A conflict on sku updates qty but keeps the columns left to the database, and reads the row's key and defaults back.
		for _, qty := range []int64{5, 5} {
			v := item{SKU: "a", Qty: qty}
			if err := items.Upsert(ctx, db, &v, "sku"); err != nil {
				t.Fatal(err)
			}
			if want := (item{ID: first.ID, SKU: "a", Qty: qty, Status: "new", CreatedAt: first.CreatedAt}); v.ID != want.ID || v.Status != want.Status || !v.CreatedAt.Equal(want.CreatedAt) {
				t.Fatalf("upsert of qty %d = %+v, want %+v", qty, v, want)
			}
			stored(t, db, v)
		}
		byKey := item{ID: first.ID, SKU: "a", Qty: 6, Status: "sold", CreatedAt: first.CreatedAt}
		if err := items.Upsert(ctx, db, &byKey); err != nil {
			t.Fatal(err)
		}
		stored(t, db, byKey)
		added := item{SKU: "c", Qty: 2}
		if err := items.Upsert(ctx, db, &added, "sku"); err != nil {
			t.Fatal(err)
		}
		if added.ID == 0 || added.ID == first.ID || added.Status != "new" {
			t.Fatalf("upsert of a new sku = %+v; want a new row", added)
		}
		stored(t, db, added)

		// v's primary key does not move an existing row: the row keeps its own, which v gets, while a new row takes v's.
		free := added.ID + 100
		moved := item{ID: free, SKU: "a", Qty: 7, Status: "new", CreatedAt: first.CreatedAt}
		if err := items.Upsert(ctx, db, &moved, "sku"); err != nil {
			t.Fatal(err)
		}
		if moved.ID != first.ID {
			t.Fatalf("upsert of sku a with id %d gave id %d, want the row's %d", free, moved.ID, first.ID)
		}
		stored(t, db, moved)
		if _, err := items.Find(ctx, db, free); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("find %d = %v, want sql.ErrNoRows", free, err)
		}
		chosen := item{ID: free, SKU: "d", Qty: 1}
		if err := items.Upsert(ctx, db, &chosen, "sku"); err != nil {
			t.Fatal(err)
		}
		if chosen.ID != free || chosen.Status != "new" {
			t.Fatalf("upsert of a new sku with id %d = %+v; want that id and the defaults", free, chosen)
		}
		stored(t, db, chosen)

		// A table without a primary key column upserts on its composite key.
		for _, qty := range []int64{1, 3} {
			if err := cartLines.Upsert(ctx, db, &cartLine{Cart: 1, Item: first.ID, Qty: qty}, "cart_id", "item_id"); err != nil {
				t.Fatal(err)
			}
		}
		lines, err := cartLines.Query(db).All(ctx)
		if err != nil || len(lines) != 1 || lines[0].Qty != 3 {
			t.Fatalf("cart lines = %+v, %v; want one line with qty 3", lines, err)
		}
	})
}

func TestAddAndForUpdate(t *testing.T) {
	runWrites(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		v := item{SKU: "a"}
		if err := items.Insert(ctx, db, &v); err != nil {
			t.Fatal(err)
		}
		// Each update adds to the stored value, so none is lost.
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if _, err := items.Query(db).Where("id", v.ID).Update(context.Background(), map[string]any{"qty": database.Add(1)}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		v.Qty = 20
		stored(t, db, v)

		// Outside a transaction the lock would end at once.
		if _, err := items.Query(db).Where("id", v.ID).ForUpdate().First(ctx); err == nil || !strings.Contains(err.Error(), "ForUpdate needs a transaction") {
			t.Fatalf("ForUpdate outside a transaction = %v", err)
		}
		// The lock makes each transaction read the value the one before it wrote.
		bump := func() error {
			return db.Transaction(context.Background(), func(ctx context.Context) error {
				got, err := items.Query(db).Where("id", v.ID).ForUpdate().First(ctx)
				if err != nil {
					return err
				}
				_, err = items.Query(db).Where("id", v.ID).Update(ctx, map[string]any{"qty": got.Qty + 1})
				return err
			})
		}
		// SQLite leaves the lock out, and without _txlock=immediate its readers that then write fail with SQLITE_BUSY.
		n := 10
		if db.Dialect() == database.SQLite {
			n = 1
		}
		for range n {
			wg.Go(func() {
				if err := bump(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		v.Qty += int64(n)
		stored(t, db, v)
	})
}

func TestCaseInsensitiveMatch(t *testing.T) {
	runWrites(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		for _, sku := range []string{"Wireless Mouse", "Keyboard"} {
			if err := items.Insert(ctx, db, &item{SKU: sku}); err != nil {
				t.Fatal(err)
			}
		}
		for _, q := range []database.Query[item]{
			items.Query(db).WhereOp("sku", database.ILike, "%MOUSE%"),
			items.Query(db).WhereOp("sku", database.IEq, "wireless mouse"),
		} {
			got, err := q.All(ctx)
			if err != nil || len(got) != 1 || got[0].SKU != "Wireless Mouse" {
				t.Errorf("found %+v, %v; want the mouse only", got, err)
			}
		}
	})
}

// A time in any zone matches the same instant, also on SQLite, which stores times as text.
func TestTimesInOtherZones(t *testing.T) {
	runWrites(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		taipei := time.FixedZone("UTC+8", 8*60*60)
		at := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
		v := item{SKU: "a", Qty: 1, CreatedAt: at.In(taipei)}
		if err := items.Insert(ctx, db, &v); err != nil {
			t.Fatal(err)
		}
		// As text, 21:59:59+08:00 sorts after 14:00:00+00:00, although it is the earlier time.
		earlier := at.Add(-time.Second).In(taipei)
		for _, q := range []database.Query[item]{
			items.Query(db).Where("created_at", at),
			items.Query(db).Where("created_at", at.In(taipei)),
			items.Query(db).WhereOp("created_at", database.Gt, earlier),
			items.Query(db).WhereOp("created_at", database.Gt, &earlier),
		} {
			if n, err := q.Count(ctx); err != nil || n != 1 {
				t.Fatalf("count = %d, %v; want 1", n, err)
			}
		}
	})
}
