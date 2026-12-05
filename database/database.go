// Package database provides typed tables, an immutable query builder, transactions and the database module on top of database/sql.
// It supports PostgreSQL, MySQL and SQLite and imports no driver; the application opens *sql.DB with the driver it chooses.
// With MySQL, open the DSN with parseTime=true so DATETIME columns scan into time.Time.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.cluion.com/cluvarc"
)

// Executor runs SQL; *DB and *Tx implement it, so the same code runs inside or outside a transaction.
type Executor interface {
	Dialect() *Dialect
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DB is the database module: it pings in Start, so a bad connection fails startup, and closes the pool in Stop.
// The embedded *sql.DB stays available for pool settings and hand-written SQL.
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

// Tx is a transaction managed by DB.Transaction; only Transaction commits or rolls it back.
type Tx struct {
	tx      *sql.Tx
	dialect *Dialect
}

// Dialect returns the database dialect.
func (tx *Tx) Dialect() *Dialect { return tx.dialect }

func (tx *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return tx.tx.ExecContext(ctx, query, args...)
}

func (tx *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return tx.tx.QueryContext(ctx, query, args...)
}

func (tx *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return tx.tx.QueryRowContext(ctx, query, args...)
}

// Transaction runs fn in a transaction: it commits when fn returns nil and rolls back when fn returns an error or panics.
// Pass tx to anything that should take part, since the transaction is not carried in ctx.
func (db *DB) Transaction(ctx context.Context, fn func(tx *Tx) error) error {
	sqlTx, err := db.BeginTx(ctx, nil)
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
	err = fn(&Tx{tx: sqlTx, dialect: db.dialect})
	finished = true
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
	return nil
}
