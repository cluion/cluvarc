package database

import (
	"errors"
	"reflect"
	"strings"
)

// IsUniqueViolation reports whether err, or an error it wraps, is a unique or primary key violation.
// It recognizes the errors of pgx and other drivers with an SQLState method, of modernc.org/sqlite and of github.com/go-sql-driver/mysql.
func IsUniqueViolation(err error) bool { return classify(err) == unique }

// IsForeignKeyViolation reports whether err, or an error it wraps, is a foreign key violation, in either direction: a row that refers to a missing one, or a delete of a row that others still refer to.
// It recognizes the same drivers as IsUniqueViolation.
func IsForeignKeyViolation(err error) bool { return classify(err) == foreignKey }

// ConstraintName returns the name of the constraint that the unique or foreign key violation in err broke, or "" when the error does not name it.
// PostgreSQL names every constraint, MySQL names keys, with PRIMARY for the primary key, and SQLite names none, since its errors list only the columns.
// Name the constraints in the migrations, such as CONSTRAINT orders_key_uq UNIQUE (user_id, idempotency_key), so the names match on PostgreSQL and MySQL; the names the databases make up differ.
func ConstraintName(err error) string {
	kind := classify(err)
	if kind != unique && kind != foreignKey {
		return ""
	}
	var pg interface{ SQLState() string }
	if errors.As(err, &pg) {
		return stringField(reflect.ValueOf(pg), "ConstraintName")
	}
	my, ok := mysqlError(err)
	if !ok {
		return ""
	}
	msg := stringField(my, "Message")
	if kind == unique {
		// Duplicate entry 'a-b' for key 'orders.orders_key_uq'; MySQL before 8.0.19 and MariaDB leave out the table.
		i := strings.LastIndex(msg, " for key '")
		if i < 0 {
			return ""
		}
		key := strings.TrimSuffix(msg[i+len(" for key '"):], "'")
		return key[strings.LastIndexByte(key, '.')+1:]
	}
	// Cannot add or update a child row: a foreign key constraint fails (`app`.`orders`, CONSTRAINT `orders_user_fk` FOREIGN KEY (`user_id`) REFERENCES ...
	if _, rest, ok := strings.Cut(msg, ", CONSTRAINT `"); ok {
		if name, _, ok := strings.Cut(rest, "` FOREIGN KEY"); ok {
			return name
		}
	}
	return ""
}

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

func mysqlNumber(err error) (uint16, bool) {
	if e, ok := mysqlError(err); ok {
		if n := e.FieldByName("Number"); n.Kind() == reflect.Uint16 {
			return uint16(n.Uint()), true
		}
	}
	return 0, false
}

// mysqlError finds a *mysql.MySQLError in err's tree by its type name, since importing the driver would register it in every app, and returns the struct.
func mysqlError(err error) (reflect.Value, bool) {
	if err == nil {
		return reflect.Value{}, false
	}
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && !v.IsNil() {
		if e := v.Elem(); e.Kind() == reflect.Struct && e.Type().Name() == "MySQLError" && e.Type().PkgPath() == "github.com/go-sql-driver/mysql" {
			return e, true
		}
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return mysqlError(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if v, ok := mysqlError(e); ok {
				return v, true
			}
		}
	}
	return reflect.Value{}, false
}

// stringField returns the string field name of the struct that v holds or points to, or "".
func stringField(v reflect.Value, name string) string {
	if v = reflect.Indirect(v); v.Kind() == reflect.Struct {
		if f := v.FieldByName(name); f.Kind() == reflect.String {
			return f.String()
		}
	}
	return ""
}
