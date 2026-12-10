package database_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/internal/dbtest"
)

type child struct {
	ID       int64  `db:"id,pk"`
	ParentID int64  `db:"parent_id"`
	Code     string `db:"code"`
}

var children = database.MustTable[child]("ct_children")

func TestConstraintViolations(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, db *database.DB) {
		ctx := t.Context()
		// MySQL ignores REFERENCES written on the column, so the key is declared on the table.
		dbtest.Exec(t, db, "CREATE TABLE ct_parents (id BIGINT PRIMARY KEY)")
		dbtest.Exec(t, db, "CREATE TABLE ct_children (id BIGINT PRIMARY KEY, parent_id BIGINT NOT NULL, code VARCHAR(20) NOT NULL, CONSTRAINT ct_children_code_uq UNIQUE (code), CONSTRAINT ct_children_code_ck CHECK (code <> 'bad'), CONSTRAINT ct_children_parent_fk FOREIGN KEY (parent_id) REFERENCES ct_parents (id))")
		dbtest.Exec(t, db, "INSERT INTO ct_parents (id) VALUES (1)")
		if err := children.Insert(ctx, db, &child{ID: 1, ParentID: 1, Code: "a"}); err != nil {
			t.Fatal(err)
		}
		_, deleteErr := db.ExecContext(ctx, "DELETE FROM ct_parents WHERE id = 1")
		// SQLite's errors name no constraint, and MySQL calls every primary key PRIMARY.
		named := func(name string) string {
			if db.Dialect() == database.SQLite {
				return ""
			}
			return name
		}
		pk := map[*database.Dialect]string{database.Postgres: "ct_children_pkey", database.MySQL: "PRIMARY"}[db.Dialect()]
		tests := []struct {
			name               string
			err                error
			unique, foreignKey bool
			constraint         string
		}{
			{"duplicate unique column", children.Insert(ctx, db, &child{ID: 2, ParentID: 1, Code: "a"}), true, false, named("ct_children_code_uq")},
			{"duplicate primary key", children.Insert(ctx, db, &child{ID: 1, ParentID: 1, Code: "b"}), true, false, pk},
			{"missing parent", children.Insert(ctx, db, &child{ID: 3, ParentID: 9, Code: "c"}), false, true, named("ct_children_parent_fk")},
			{"parent still referenced", deleteErr, false, true, named("ct_children_parent_fk")},
			{"wrapped", fmt.Errorf("create: %w", children.Insert(ctx, db, &child{ID: 4, ParentID: 1, Code: "a"})), true, false, named("ct_children_code_uq")},
			{"other error", children.Insert(ctx, db, &child{ID: 5, ParentID: 1}), false, false, ""},
			{"check violation", children.Insert(ctx, db, &child{ID: 6, ParentID: 1, Code: "bad"}), false, false, ""},
			{"nil", nil, false, false, ""},
		}
		for _, tt := range tests {
			if got := database.ConstraintName(tt.err); got != tt.constraint {
				t.Errorf("%s: ConstraintName(%v) = %q, want %q", tt.name, tt.err, got, tt.constraint)
			}
			if got := database.IsUniqueViolation(tt.err); got != tt.unique {
				t.Errorf("%s: IsUniqueViolation(%v) = %v", tt.name, tt.err, got)
			}
			if got := database.IsForeignKeyViolation(tt.err); got != tt.foreignKey {
				t.Errorf("%s: IsForeignKeyViolation(%v) = %v", tt.name, tt.err, got)
			}
		}
	})
}

// sqlStateError stands in for the errors of pgx and other drivers with an SQLState method.
type sqlStateError string

func (e sqlStateError) Error() string    { return "SQLSTATE " + string(e) }
func (e sqlStateError) SQLState() string { return string(e) }

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{sqlStateError("40001"), true},
		{sqlStateError("40P01"), true},
		{sqlStateError("23505"), false},
		{&mysql.MySQLError{Number: 1205}, true},
		{fmt.Errorf("book: %w", &mysql.MySQLError{Number: 1213}), true},
		{errors.Join(errors.New("rollback to savepoint"), &mysql.MySQLError{Number: 1213}), true},
		{&mysql.MySQLError{Number: 1062}, false},
		{errors.New("other"), false},
		{nil, false},
	}
	for _, tt := range tests {
		if got := database.IsRetryable(tt.err); got != tt.want {
			t.Errorf("IsRetryable(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

// MySQL names the constraint inside its message, whose other parts, such as the duplicate value, may hold any text.
func TestConstraintNameFromMySQLMessages(t *testing.T) {
	tests := []struct {
		number uint16
		msg    string
		want   string
	}{
		{1062, "Duplicate entry 'x' for key 'y' for key 'orders_key_uq'", "orders_key_uq"}, // MySQL before 8.0.19
		{1452, "Cannot add or update a child row: a foreign key constraint fails (`app`.`orders`, CONSTRAINT `orders_user_fk` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`))", "orders_user_fk"},
		{1216, "Cannot add or update a child row: a foreign key constraint fails", ""},
		{1213, "Deadlock found when trying to get lock (`app`.`orders`, CONSTRAINT `k` FOREIGN KEY)", ""},
	}
	for _, tt := range tests {
		if got := database.ConstraintName(fmt.Errorf("insert: %w", &mysql.MySQLError{Number: tt.number, Message: tt.msg})); got != tt.want {
			t.Errorf("ConstraintName(%d %q) = %q, want %q", tt.number, tt.msg, got, tt.want)
		}
	}
}
