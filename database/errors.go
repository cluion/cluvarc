package database

import (
	"errors"
	"reflect"
)

// IsUniqueViolation reports whether err, or an error it wraps, is a unique or primary key violation.
// It recognizes the errors of pgx and other drivers with an SQLState method, of modernc.org/sqlite and of github.com/go-sql-driver/mysql.
func IsUniqueViolation(err error) bool { return classify(err) == unique }

// IsForeignKeyViolation reports whether err, or an error it wraps, is a foreign key violation, in either direction: a row that refers to a missing one, or a delete of a row that others still refer to.
// It recognizes the same drivers as IsUniqueViolation.
func IsForeignKeyViolation(err error) bool { return classify(err) == foreignKey }

// IsRetryable reports whether err, or an error it wraps, means that a transaction lost a conflict with another and may succeed when run again from the start.
// Those errors are a deadlock or serialization failure on PostgreSQL, a deadlock or lock wait timeout on MySQL, and a busy database on SQLite.
// It recognizes the same drivers as IsUniqueViolation; MaxAttempts makes Transaction retry on these errors.
func IsRetryable(err error) bool { return classify(err) == retryable }

type errorKind int

const (
	otherError errorKind = iota
	unique
	foreignKey
	retryable
)

func classify(err error) errorKind {
	var pg interface{ SQLState() string }
	if errors.As(err, &pg) {
		switch pg.SQLState() {
		case "23505":
			return unique
		case "23503":
			return foreignKey
		case "40001", "40P01": // serialization_failure, deadlock_detected
			return retryable
		}
	}
	var lite interface{ Code() int }
	if errors.As(err, &lite) {
		switch code := lite.Code(); {
		case code == 2067 || code == 1555 || code == 2579: // SQLITE_CONSTRAINT_UNIQUE, SQLITE_CONSTRAINT_PRIMARYKEY, SQLITE_CONSTRAINT_ROWID
			return unique
		case code == 787: // SQLITE_CONSTRAINT_FOREIGNKEY
			return foreignKey
		case code&0xff == 5: // SQLITE_BUSY and its extended codes, such as SQLITE_BUSY_SNAPSHOT
			return retryable
		}
	}
	if n, ok := mysqlNumber(err); ok {
		switch n {
		case 1062, 1586: // ER_DUP_ENTRY, ER_DUP_ENTRY_WITH_KEY_NAME
			return unique
		case 1216, 1217, 1451, 1452: // ER_NO_REFERENCED_ROW, ER_ROW_IS_REFERENCED and their _2 forms
			return foreignKey
		case 1213, 1205: // ER_LOCK_DEADLOCK, ER_LOCK_WAIT_TIMEOUT
			return retryable
		}
	}
	return otherError
}

// mysqlNumber finds a *mysql.MySQLError in err's tree by its type name, since importing the driver would register it in every app.
func mysqlNumber(err error) (uint16, bool) {
	if err == nil {
		return 0, false
	}
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && !v.IsNil() {
		if e := v.Elem(); e.Kind() == reflect.Struct && e.Type().Name() == "MySQLError" && e.Type().PkgPath() == "github.com/go-sql-driver/mysql" {
			if n := e.FieldByName("Number"); n.Kind() == reflect.Uint16 {
				return uint16(n.Uint()), true
			}
		}
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return mysqlNumber(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if n, ok := mysqlNumber(e); ok {
				return n, true
			}
		}
	}
	return 0, false
}
