// Package database provides typed tables, an immutable query builder, transactions and the database module on top of database/sql.
// It supports PostgreSQL, MySQL and SQLite and imports no driver; the application opens *sql.DB with the driver it chooses.
// With MySQL, open the DSN with parseTime=true so DATETIME columns scan into time.Time.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cluion/cluvarc"
)

// Executor runs SQL; *DB implements it and takes part in the transaction that ctx carries, if any.
type Executor interface {
	Dialect() *Dialect
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DB is the database module: it pings in Start, so a bad connection fails startup, and closes the pool in Stop.
// The embedded *sql.DB stays available for pool settings; its methods never take part in a transaction.
type DB struct {
	*sql.DB
	dialect *Dialect
}

// New wraps db with its dialect; configure the pool on db itself, such as with SetMaxOpenConns.
func New(db *sql.DB, d *Dialect) *DB {
	// Dialects are compared by identity, so a copy or a hand-made Dialect would build wrong SQL.
	if db == nil || d != Postgres && d != MySQL && d != SQLite {
		panic("database: New requires a *sql.DB and one of Postgres, MySQL or SQLite")
	}
	return &DB{DB: db, dialect: d}
}

// ID returns "framework.database", so an App can register only one DB.
func (db *DB) ID() cluvarc.ModuleID { return "framework.database" }

// Dialect returns the database dialect.
func (db *DB) Dialect() *Dialect { return db.dialect }

// Start checks that the database is reachable.
func (db *DB) Start(ctx context.Context) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("database: ping: %w", err)
	}
	return nil
}

// Stop closes the connection pool.
func (db *DB) Stop(context.Context) error {
	if err := db.Close(); err != nil {
		return fmt.Errorf("database: close: %w", err)
	}
	return nil
}

// ExecContext runs a statement, in the transaction ctx carries if there is one.
func (db *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	args = db.args(args)
	if t := db.tx(ctx); t != nil {
		res, err := t.ExecContext(ctx, query, args...)
		db.ended(t, err)
		return res, err
	}
	return db.DB.ExecContext(ctx, query, args...)
}

// QueryContext runs a query, in the transaction ctx carries if there is one.
func (db *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	args = db.args(args)
	if t := db.tx(ctx); t != nil {
		rows, err := t.QueryContext(ctx, query, args...)
		db.ended(t, err)
		return rows, err
	}
	return db.DB.QueryContext(ctx, query, args...)
}

// QueryRowContext runs a query that returns at most one row, in the transaction ctx carries if there is one.
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	args = db.args(args)
	if t := db.tx(ctx); t != nil {
		row := t.QueryRowContext(ctx, query, args...)
		db.ended(t, row.Err())
		return row
	}
	return db.DB.QueryRowContext(ctx, query, args...)
}

// args returns args with times in UTC on SQLite, which stores them as text, so that times given in other zones compare correctly.
func (db *DB) args(args []any) []any {
	if db.dialect != SQLite {
		return args
	}
	var out []any
	for i, a := range args {
		var utc time.Time
		switch v := a.(type) {
		case time.Time:
			utc = v.UTC()
		case *time.Time:
			if v == nil {
				continue
			}
			utc = v.UTC()
		default:
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = utc
	}
	if out == nil {
		return args
	}
	return out
}

// ended rolls t back when err shows that MySQL has already ended the transaction, as it does after a deadlock, so the later queries of its fn fail instead of each committing at once.
// A lock wait timeout counts too, since with innodb_rollback_on_timeout it ends the transaction as well.
func (db *DB) ended(t *txState, err error) {
	if err != nil && db.dialect == MySQL && IsRetryable(err) {
		t.abort(err)
	}
}

// txKey keys the transaction of one DB in a context, so a transaction of another DB is never picked up.
type txKey struct{ db *DB }

// txState is a running transaction and the number of savepoints made in it so far.
type txState struct {
	*sql.Tx
	isolation  sql.IsolationLevel
	savepoints atomic.Int64
	// aborted holds why the transaction was rolled back before its fn returned.
	aborted atomic.Pointer[error]
	// mu guards afterCommit, the functions AfterCommit added.
	mu          sync.Mutex
	afterCommit []func(context.Context)
}

// abort rolls the whole transaction back when one of its savepoints failed, or MySQL ended it.
// The database may have ended the transaction already, as MySQL does after a deadlock; carrying on would run later statements outside it, each committed at once.
func (t *txState) abort(cause error) {
	t.aborted.CompareAndSwap(nil, &cause)
	_ = t.Tx.Rollback()
}

func (db *DB) tx(ctx context.Context) *txState {
	t, _ := ctx.Value(txKey{db}).(*txState)
	return t
}

// AfterCommit runs fn once the transaction that ctx carries has committed, or at once when ctx carries no transaction of db.
// Use it for work that must not happen unless the data is saved, such as sending mail or publishing events whose listeners act outside the database.
// fn is dropped if the transaction rolls back, or the nested Transaction it was added in does; with MaxAttempts, only the attempt that commits runs its functions.
// The outermost Transaction runs them in the order they were added, with the ctx it was called with, before it returns.
// The data stays committed whatever they do, so they handle their own errors, such as by logging them.
// A panic in one of them propagates from Transaction after the commit, and the later ones do not run; recover in a function that may panic.
func (db *DB) AfterCommit(ctx context.Context, fn func(ctx context.Context)) {
	t := db.tx(ctx)
	if t == nil {
		fn(ctx)
		return
	}
	t.mu.Lock()
	t.afterCommit = append(t.afterCommit, fn)
	t.mu.Unlock()
}

// Transaction runs fn in a transaction that fn's ctx carries: every query that db runs with that ctx, through tables, queries and the services that use them, takes part in it.
// It commits when fn returns nil and rolls back when fn returns an error or panics.
// With MaxAttempts it runs fn again after a deadlock or another error that IsRetryable recognizes.
// It uses the database's default isolation level unless Isolation sets another.
// Work that must wait for the commit, such as sending mail, goes in AfterCommit.
// Called with a ctx that already carries a transaction of db, it runs fn in a savepoint instead: an error undoes only fn's work, and the outer transaction carries on or rolls back as its own fn decides.
// If the savepoint itself fails, the outer transaction is rolled back too: its later queries fail with sql.ErrTxDone, and its Transaction returns an error.
// The same happens on MySQL when a query fails with a deadlock or lock wait timeout, nested or not, since MySQL may have ended the whole transaction already.
// fn's ctx must not be used once fn returns, since its transaction has ended; queries with it then fail with sql.ErrTxDone.
func (db *DB) Transaction(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error {
	cfg := txConfig{attempts: 1}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.attempts < 1 {
		return fmt.Errorf("database: MaxAttempts must be at least 1, got %d", cfg.attempts)
	}
	switch cfg.isolation {
	case sql.LevelDefault, sql.LevelReadUncommitted, sql.LevelReadCommitted, sql.LevelRepeatableRead, sql.LevelSerializable:
	default:
		return fmt.Errorf("database: Isolation takes read uncommitted, read committed, repeatable read or serializable, got %v", cfg.isolation)
	}
	if t := db.tx(ctx); t != nil {
		if cfg.isolation != sql.LevelDefault && cfg.isolation != t.isolation {
			return fmt.Errorf("database: a nested Transaction runs at its outer transaction's isolation level, %v, not %v", t.isolation, cfg.isolation)
		}
		return t.savepoint(ctx, fn)
	}
	for attempt := 1; ; attempt++ {
		err := db.runTx(ctx, fn, cfg.isolation)
		if err == nil || attempt == cfg.attempts || !IsRetryable(err) {
			return err
		}
		select {
		case <-time.After(retryDelay(attempt)):
		case <-ctx.Done():
			return errors.Join(err, context.Cause(ctx))
		}
	}
}

// TxOption configures a Transaction.
type TxOption func(*txConfig)

type txConfig struct {
	attempts  int
	isolation sql.IsolationLevel
}

// MaxAttempts runs a transaction up to n times, 1 by default, while it fails with an error that IsRetryable recognizes.
// Each new attempt waits a little longer than the one before, with jitter, so the transactions that collided do not collide again.
// fn then may run more than once: it should change nothing outside the transaction, such as by sending mail, except through AfterCommit, and should reset at its start what it sets for the caller.
// A nested Transaction does not retry, since on MySQL its error has already ended the whole transaction; the outermost Transaction retries when the error reaches it.
func MaxAttempts(n int) TxOption { return func(c *txConfig) { c.attempts = n } }

// Isolation runs the transaction at level instead of the database's default: sql.LevelReadUncommitted, LevelReadCommitted, LevelRepeatableRead or LevelSerializable.
// SQLite ignores it, since its transactions are always serializable.
// Stricter levels fail more transactions with errors that IsRetryable recognizes, such as PostgreSQL's serialization failures, so add MaxAttempts.
// A nested Transaction cannot change the level: one that asks for a level other than its outer transaction's returns an error.
func Isolation(level sql.IsolationLevel) TxOption { return func(c *txConfig) { c.isolation = level } }

// retryDelay grows from 5–10ms before the second attempt up to 0.5–1s.
func retryDelay(attempt int) time.Duration {
	d := min(10*time.Millisecond<<min(attempt-1, 7), time.Second)
	return d/2 + rand.N(d/2)
}

func (db *DB) runTx(ctx context.Context, fn func(ctx context.Context) error, level sql.IsolationLevel) error {
	sqlTx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: level})
	if err != nil {
		return fmt.Errorf("database: begin: %w", err)
	}
	finished := false
	defer func() {
		// fn panicked or called runtime.Goexit, as t.Fatal does; the panic keeps propagating after the rollback.
		if !finished {
			_ = sqlTx.Rollback()
		}
	}()
	t := &txState{Tx: sqlTx, isolation: level}
	err = fn(context.WithValue(ctx, txKey{db}, t))
	finished = true
	// fn may return the ErrTxDone of a later query, which hides the cause, such as a deadlock that the caller retries on.
	if cause := t.aborted.Load(); cause != nil && (err == nil || errors.Is(err, sql.ErrTxDone)) {
		return fmt.Errorf("database: transaction rolled back: %w", *cause)
	}
	if err != nil {
		// ErrTxDone means ctx was canceled and database/sql already rolled back.
		if rbErr := sqlTx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			return errors.Join(err, fmt.Errorf("database: rollback: %w", rbErr))
		}
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("database: commit: %w", err)
	}
	t.mu.Lock()
	after := t.afterCommit
	t.mu.Unlock()
	for _, fn := range after {
		fn(ctx)
	}
	return nil
}

// savepoint runs fn in a savepoint of t.
func (t *txState) savepoint(ctx context.Context, fn func(ctx context.Context) error) error {
	name := "cluvarc_" + strconv.FormatInt(t.savepoints.Add(1), 10)
	if _, err := t.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		err = fmt.Errorf("database: savepoint: %w", err)
		t.abort(err)
		return err
	}
	t.mu.Lock()
	added := len(t.afterCommit)
	t.mu.Unlock()
	// A canceled ctx must not stop the rollback; once database/sql has ended the transaction, it reports ErrTxDone.
	rollback := func() error {
		// What fn added to AfterCommit is undone with its work.
		t.mu.Lock()
		t.afterCommit = t.afterCommit[:added]
		t.mu.Unlock()
		_, err := t.ExecContext(context.WithoutCancel(ctx), "ROLLBACK TO SAVEPOINT "+name)
		if errors.Is(err, sql.ErrTxDone) {
			return nil
		}
		return err
	}
	finished := false
	defer func() {
		// A caller that recovers the panic keeps the transaction, so undo fn's work; the panic matters more than a failed rollback.
		if !finished {
			if err := rollback(); err != nil {
				t.abort(fmt.Errorf("database: rollback to savepoint after a panic: %w", err))
			}
		}
	}()
	err := fn(ctx)
	finished = true
	if err != nil {
		if rbErr := rollback(); rbErr != nil {
			err = errors.Join(err, fmt.Errorf("database: rollback to savepoint, so the whole transaction was rolled back: %w", rbErr))
			t.abort(err)
		}
		return err
	}
	if _, err := t.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		err = fmt.Errorf("database: release savepoint, so the whole transaction was rolled back: %w", err)
		t.abort(err)
		return err
	}
	return nil
}
