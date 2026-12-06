// Package sqldb opens the database of the database scenario for the apps that use database/sql directly.
// It lives apart from package scenario so that the apps without a database do not link a driver.
package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// MaxConns is the pool size every app in the database scenario uses.
const MaxConns = 10

// Open connects to DATABASE_URL with MaxConns open connections.
// DB_MAX_IDLE_CONNS sets how many of them stay open when idle, MaxConns by default.
func Open() (*sql.DB, error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	idle := MaxConns
	if s := os.Getenv("DB_MAX_IDLE_CONNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, err
		}
		idle = n
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(MaxConns)
	db.SetMaxIdleConns(idle)
	return db, db.PingContext(context.Background())
}
