package database_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"

	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/internal/dbtest"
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
		dbtest.Exec(t, db, "CREATE TABLE ct_children (id BIGINT PRIMARY KEY, parent_id BIGINT NOT NULL, code VARCHAR(20) NOT NULL UNIQUE, FOREIGN KEY (parent_id) REFERENCES ct_parents (id))")
		dbtest.Exec(t, db, "INSERT INTO ct_parents (id) VALUES (1)")
		if err := children.Insert(ctx, db, &child{ID: 1, ParentID: 1, Code: "a"}); err != nil {
			t.Fatal(err)
		}
		_, deleteErr := db.ExecContext(ctx, "DELETE FROM ct_parents WHERE id = 1")
		tests := []struct {
			name               string
			err                error
			unique, foreignKey bool
		}{
			{"duplicate unique column", children.Insert(ctx, db, &child{ID: 2, ParentID: 1, Code: "a"}), true, false},
			{"duplicate primary key", children.Insert(ctx, db, &child{ID: 1, ParentID: 1, Code: "b"}), true, false},
			{"missing parent", children.Insert(ctx, db, &child{ID: 3, ParentID: 9, Code: "c"}), false, true},
			{"parent still referenced", deleteErr, false, true},
			{"wrapped", fmt.Errorf("create: %w", children.Insert(ctx, db, &child{ID: 4, ParentID: 1, Code: "a"})), true, false},
			{"other error", children.Insert(ctx, db, &child{ID: 5, ParentID: 1}), false, false},
			{"nil", nil, false, false},
		}
		for _, tt := range tests {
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
