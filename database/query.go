package database

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Direction is a sort direction.
type Direction int

// Sort directions.
const (
	Asc Direction = iota
	Desc
)

// Op is a comparison operator for WhereOp.
// Text comparison follows the column collation, which differs by database: MySQL ignores case for = and LIKE by default, PostgreSQL does not, and SQLite's LIKE ignores ASCII case only.
// IEq and ILike ignore case on every database by comparing LOWER(column) with LOWER(value), for string values only.
// SQLite's LOWER folds ASCII letters only, and an index on the column does not serve them; an index on LOWER(column) does.
type Op string

// Comparison operators.
const (
	Eq    Op = "="
	Ne    Op = "<>"
	Lt    Op = "<"
	Le    Op = "<="
	Gt    Op = ">"
	Ge    Op = ">="
	Like  Op = "LIKE"
	IEq   Op = "IEQ"
	ILike Op = "ILIKE"
)

const (
	opIn      = "IN"
	opNull    = "IS NULL"
	opNotNull = "IS NOT NULL"
)

type condition struct {
	column string
	op     string
	args   []any
}

type ordering struct {
	column string
	dir    Direction
}

// Addition adds to a column's value in Query.Update; Add makes one.
type Addition struct{ n any }

type number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64
}

// Add adds n to a column in Query.Update, such as map[string]any{"stock": database.Add(-qty)}.
// The database adds it to the row's value as it updates the row, so concurrent updates are not lost.
func Add[N number](n N) Addition { return Addition{n: n} }

// Query builds and runs a query on a table.
// It is immutable: every method returns a new Query, so a partly built query can be reused safely.
// A builder error, such as an unknown column, is returned when the query runs.
type Query[T any] struct {
	table     *Table[T]
	exec      Executor
	conds     []condition
	orders    []ordering
	limit     int
	offset    int
	forUpdate bool
	err       error
}

// Where adds the condition column = value.
func (q Query[T]) Where(column string, value any) Query[T] {
	return q.WhereOp(column, Eq, value)
}

// WhereOp adds the condition column op value, such as WhereOp("age", database.Ge, 18).
func (q Query[T]) WhereOp(column string, op Op, value any) Query[T] {
	switch {
	case !slices.Contains([]Op{Eq, Ne, Lt, Le, Gt, Ge, Like, IEq, ILike}, op):
		return q.fail(fmt.Errorf("unknown operator %q", op))
	case isNil(value):
		return q.fail(fmt.Errorf("nil value for %q; use WhereNull or WhereNotNull", column))
	case isList(value):
		return q.fail(fmt.Errorf("list value for %q; use WhereIn", column))
	case (op == IEq || op == ILike) && reflect.TypeOf(value).Kind() != reflect.String:
		return q.fail(fmt.Errorf("%s needs a string value for %q, got %T", op, column, value))
	}
	return q.add(condition{column: column, op: string(op), args: []any{value}})
}

// WhereIn adds the condition column IN (values); with no values it matches no rows.
// A single slice, as in WhereIn("id", ids), stands for its elements.
func (q Query[T]) WhereIn(column string, values ...any) Query[T] {
	if len(values) == 1 && values[0] != nil && isList(values[0]) {
		list := reflect.ValueOf(values[0])
		values = make([]any, list.Len())
		for i := range values {
			values[i] = list.Index(i).Interface()
		}
	}
	return q.add(condition{column: column, op: opIn, args: slices.Clone(values)})
}

// WhereNull adds the condition column IS NULL.
func (q Query[T]) WhereNull(column string) Query[T] {
	return q.add(condition{column: column, op: opNull})
}

// WhereNotNull adds the condition column IS NOT NULL.
func (q Query[T]) WhereNotNull(column string) Query[T] {
	return q.add(condition{column: column, op: opNotNull})
}

// OrderBy adds a sort column; earlier calls take precedence.
func (q Query[T]) OrderBy(column string, dir Direction) Query[T] {
	if err := q.checkColumn(column); err != nil {
		return q.fail(err)
	}
	if dir != Asc && dir != Desc {
		return q.fail(fmt.Errorf("unknown direction %d", dir))
	}
	q.orders = append(slices.Clip(q.orders), ordering{column: column, dir: dir})
	return q
}

// ForUpdate locks the rows that All or First read until the transaction ends, so other transactions that lock or change them wait.
// Run on a *DB, All and First return an error when ctx carries no transaction of it, as the lock would end at once.
// SQLite has no row locks and leaves it out; with _txlock=immediate, as the project template sets, a transaction holds the database's write lock from its start.
func (q Query[T]) ForUpdate() Query[T] {
	q.forUpdate = true
	return q
}

// Limit returns at most n rows.
func (q Query[T]) Limit(n int) Query[T] {
	if n < 0 {
		return q.fail(fmt.Errorf("negative limit %d", n))
	}
	q.limit = n
	return q
}

// Offset skips the first n rows.
func (q Query[T]) Offset(n int) Query[T] {
	if n < 0 {
		return q.fail(fmt.Errorf("negative offset %d", n))
	}
	q.offset = n
	return q
}

func (q Query[T]) add(c condition) Query[T] {
	if err := q.checkColumn(c.column); err != nil {
		return q.fail(err)
	}
	q.conds = append(slices.Clip(q.conds), c)
	return q
}

func (q Query[T]) checkColumn(column string) error {
	if _, ok := q.table.m.byName[column]; !ok {
		return fmt.Errorf("unknown column %q", column)
	}
	return nil
}

func (q Query[T]) fail(err error) Query[T] {
	if q.err == nil {
		q.err = q.table.errorf("%w", err)
	}
	return q
}

func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// isList reports slices and arrays other than []byte, which is a single binary value.
func isList(v any) bool {
	t := reflect.TypeOf(v)
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return t.Elem().Kind() != reflect.Uint8
	}
	return false
}

// All returns every matching row.
func (q Query[T]) All(ctx context.Context) ([]T, error) {
	query, args, err := q.selectSQL()
	if err != nil {
		return nil, err
	}
	if db, ok := q.exec.(*DB); ok && q.forUpdate && db.tx(ctx) == nil {
		return nil, q.table.errorf("ForUpdate needs a transaction; run the query inside db.Transaction")
	}
	rows, err := q.exec.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, q.table.errorf("query: %w", err)
	}
	defer rows.Close()
	var (
		out  []T
		v    T
		zero T
		dest = q.table.m.dest(reflect.ValueOf(&v).Elem())
	)
	for rows.Next() {
		// A Scanner such as a JSON map type may reuse what it finds, so each row starts from zero.
		v = zero
		if err := rows.Scan(dest...); err != nil {
			return nil, q.table.errorf("scan: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, q.table.errorf("query: %w", err)
	}
	return out, nil
}

// First returns the first matching row, or an error matching sql.ErrNoRows.
func (q Query[T]) First(ctx context.Context) (T, error) {
	rows, err := q.Limit(1).All(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	if len(rows) == 0 {
		var zero T
		return zero, q.table.errorf("%w", sql.ErrNoRows)
	}
	return rows[0], nil
}

// Count returns how many rows match; it does not accept Limit, Offset or OrderBy.
func (q Query[T]) Count(ctx context.Context) (int64, error) {
	query, args, err := q.aggregateSQL("SELECT COUNT(*) FROM ", "")
	if err != nil {
		return 0, err
	}
	var n int64
	if err := q.exec.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, q.table.errorf("count: %w", err)
	}
	return n, nil
}

// Exists reports whether any row matches; it does not accept Limit, Offset or OrderBy.
func (q Query[T]) Exists(ctx context.Context) (bool, error) {
	query, args, err := q.aggregateSQL("SELECT 1 FROM ", " LIMIT 1")
	if err != nil {
		return false, err
	}
	var one int
	err = q.exec.QueryRowContext(ctx, query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, q.table.errorf("exists: %w", err)
	}
	return true, nil
}

// Update sets the given columns on every matching row and returns how many rows the database reports as affected.
// A value made by Add adds to the column instead of replacing it.
// It needs at least one condition.
// On MySQL, rows whose values do not change are not counted.
func (q Query[T]) Update(ctx context.Context, set map[string]any) (int64, error) {
	if err := q.checkWrite(); err != nil {
		return 0, err
	}
	if len(set) == 0 {
		return 0, q.table.errorf("update: no columns to set")
	}
	names := make([]string, 0, len(set))
	for name := range set {
		if err := q.checkColumn(name); err != nil {
			return 0, q.table.errorf("update: %w", err)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	d := q.exec.Dialect()
	var b strings.Builder
	b.WriteString("UPDATE ")
	d.quoteTo(&b, q.table.name)
	args := make([]any, 0, len(set))
	for i, name := range names {
		if i == 0 {
			b.WriteString(" SET ")
		} else {
			b.WriteString(", ")
		}
		d.quoteTo(&b, name)
		b.WriteString(" = ")
		v := set[name]
		if a, ok := v.(Addition); ok {
			d.quoteTo(&b, name)
			b.WriteString(" + ")
			v = a.n
		}
		args = append(args, v)
		b.WriteString(d.Placeholder(len(args)))
	}
	args = q.whereSQL(&b, d, args)
	return q.exec2(ctx, "update", b.String(), args)
}

// Delete deletes every matching row and returns how many were deleted; it needs at least one condition.
func (q Query[T]) Delete(ctx context.Context) (int64, error) {
	if err := q.checkWrite(); err != nil {
		return 0, err
	}
	d := q.exec.Dialect()
	var b strings.Builder
	b.WriteString("DELETE FROM ")
	d.quoteTo(&b, q.table.name)
	args := q.whereSQL(&b, d, nil)
	return q.exec2(ctx, "delete", b.String(), args)
}

func (q Query[T]) exec2(ctx context.Context, action, query string, args []any) (int64, error) {
	res, err := q.exec.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, q.table.errorf("%s: %w", action, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, q.table.errorf("%s: rows affected: %w", action, err)
	}
	return n, nil
}

func (q Query[T]) checkWrite() error {
	switch {
	case q.err != nil:
		return q.err
	case len(q.conds) == 0:
		return q.table.errorf("%w", errNoConditions)
	case q.limit >= 0 || q.offset >= 0 || len(q.orders) > 0 || q.forUpdate:
		return q.table.errorf("Update and Delete do not accept Limit, Offset, OrderBy or ForUpdate")
	}
	return nil
}

func (q Query[T]) selectSQL() (string, []any, error) {
	if q.err != nil {
		return "", nil, q.err
	}
	d := q.exec.Dialect()
	var b strings.Builder
	b.WriteString("SELECT ")
	for i, c := range q.table.m.columns {
		if i > 0 {
			b.WriteString(", ")
		}
		d.quoteTo(&b, c.name)
	}
	b.WriteString(" FROM ")
	d.quoteTo(&b, q.table.name)
	args := q.whereSQL(&b, d, nil)
	for i, o := range q.orders {
		if i == 0 {
			b.WriteString(" ORDER BY ")
		} else {
			b.WriteString(", ")
		}
		d.quoteTo(&b, o.column)
		if o.dir == Desc {
			b.WriteString(" DESC")
		}
	}
	switch {
	case q.limit >= 0:
		fmt.Fprintf(&b, " LIMIT %d", q.limit)
	case q.offset >= 0 && d == MySQL:
		// MySQL needs LIMIT before OFFSET; this is its documented "all rows" value.
		b.WriteString(" LIMIT 18446744073709551615")
	case q.offset >= 0 && d == SQLite:
		b.WriteString(" LIMIT -1")
	}
	if q.offset >= 0 {
		fmt.Fprintf(&b, " OFFSET %d", q.offset)
	}
	if q.forUpdate && d != SQLite {
		b.WriteString(" FOR UPDATE")
	}
	return b.String(), args, nil
}

func (q Query[T]) aggregateSQL(prefix, suffix string) (string, []any, error) {
	if q.err != nil {
		return "", nil, q.err
	}
	if q.limit >= 0 || q.offset >= 0 || len(q.orders) > 0 || q.forUpdate {
		return "", nil, q.table.errorf("Count and Exists do not accept Limit, Offset, OrderBy or ForUpdate")
	}
	d := q.exec.Dialect()
	var b strings.Builder
	b.WriteString(prefix)
	d.quoteTo(&b, q.table.name)
	args := q.whereSQL(&b, d, nil)
	b.WriteString(suffix)
	return b.String(), args, nil
}

// whereSQL writes the conditions joined by AND and returns args with their values appended.
func (q Query[T]) whereSQL(b *strings.Builder, d *Dialect, args []any) []any {
	for i, c := range q.conds {
		if i == 0 {
			b.WriteString(" WHERE ")
		} else {
			b.WriteString(" AND ")
		}
		if c.op == opIn && len(c.args) == 0 {
			b.WriteString("1 = 0")
			continue
		}
		if c.op == string(IEq) || c.op == string(ILike) {
			op := " = "
			if c.op == string(ILike) {
				op = " LIKE "
			}
			b.WriteString("LOWER(")
			d.quoteTo(b, c.column)
			args = append(args, c.args[0])
			b.WriteString(")" + op + "LOWER(" + d.Placeholder(len(args)) + ")")
			continue
		}
		d.quoteTo(b, c.column)
		b.WriteString(" " + c.op)
		switch c.op {
		case opNull, opNotNull:
		case opIn:
			b.WriteString(" (")
			for j, v := range c.args {
				if j > 0 {
					b.WriteString(", ")
				}
				args = append(args, v)
				b.WriteString(d.Placeholder(len(args)))
			}
			b.WriteByte(')')
		default:
			args = append(args, c.args[0])
			b.WriteString(" " + d.Placeholder(len(args)))
		}
	}
	return args
}
