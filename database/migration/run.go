package migration

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
)

// State is the state of one migration.
type State string

// Migration states; Modified, Missing and OutOfOrder make Up and Rollback refuse to run.
const (
	Pending    State = "pending"
	Applied    State = "applied"
	Modified   State = "modified"     // applied, but the up file changed afterwards
	Missing    State = "missing"      // applied, but its file is gone
	OutOfOrder State = "out-of-order" // not applied, but older than an applied migration of its module
)

// Status describes one migration; AppliedAt is zero unless it was applied.
type Status struct {
	Module    cluvarc.ModuleID
	Version   int64
	Name      string
	State     State
	AppliedAt time.Time
}

func (s Status) String() string { return fmt.Sprintf("%s %d_%s", s.Module, s.Version, s.Name) }

type record struct {
	Module    string `db:"module"`
	Version   int64  `db:"version"`
	Name      string `db:"name"`
	Checksum  string `db:"checksum"`
	AppliedAt string `db:"applied_at"`
}

var records = database.MustTable[record]("cluvarc_migrations")

// applied_at is an RFC 3339 UTC string so the column type is the same on every database.
const createTable = `CREATE TABLE IF NOT EXISTS cluvarc_migrations (
	module VARCHAR(255) NOT NULL,
	version BIGINT NOT NULL,
	name VARCHAR(255) NOT NULL,
	checksum CHAR(64) NOT NULL,
	applied_at VARCHAR(64) NOT NULL,
	PRIMARY KEY (module, version)
)`

// entry is a status with its file, which is nil when the file is missing.
type entry struct {
	Status
	file *file
}

// runner is what *sql.Conn and *sql.Tx have in common.
type runner interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// executor gives a connection or transaction the dialect that database.Table needs.
type executor struct {
	runner
	d *database.Dialect
}

func (e executor) Dialect() *database.Dialect { return e.d }

// Up applies every pending migration, module by module in source order, and returns those it applied.
// When a migration fails, the ones before it stay applied and are returned with the error.
// It applies nothing while a pending up file has only comments, such as the stub that cluvarc make migration writes.
func (m *Migrator) Up(ctx context.Context) ([]Status, error) {
	return m.session(ctx, func(conn *sql.Conn, entries []entry) ([]Status, error) {
		if err := problems(entries); err != nil {
			return nil, err
		}
		return m.apply(ctx, conn, filter(entries, func(e entry) bool { return e.State == Pending }))
	})
}

// UpModule applies the pending migrations of one module; modules before it must have none pending.
func (m *Migrator) UpModule(ctx context.Context, module cluvarc.ModuleID) ([]Status, error) {
	pos := slices.Index(m.modules, module)
	if pos < 0 {
		return nil, fmt.Errorf("migration: unknown module %s", module)
	}
	return m.session(ctx, func(conn *sql.Conn, entries []entry) ([]Status, error) {
		if err := problems(entries); err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.State == Pending && m.order(e.Module) < pos {
				return nil, fmt.Errorf("migration: %s must run before module %s", e, module)
			}
		}
		return m.apply(ctx, conn, filter(entries, func(e entry) bool { return e.State == Pending && e.Module == module }))
	})
}

// Rollback reverts the last steps applied migrations of module, newest first, and returns those it reverted.
// It refuses while a module after this one in source order has applied migrations, since they may depend on it.
func (m *Migrator) Rollback(ctx context.Context, module cluvarc.ModuleID, steps int) ([]Status, error) {
	pos := slices.Index(m.modules, module)
	if pos < 0 {
		return nil, fmt.Errorf("migration: unknown module %s", module)
	}
	if steps < 1 {
		return nil, fmt.Errorf("migration: steps must be at least 1, got %d", steps)
	}
	return m.session(ctx, func(conn *sql.Conn, entries []entry) ([]Status, error) {
		if err := problems(entries); err != nil {
			return nil, err
		}
		var applied []entry
		for _, e := range entries {
			if e.State != Applied {
				continue
			}
			switch o := m.order(e.Module); {
			case o > pos:
				return nil, fmt.Errorf("migration: module %s comes after %s and has applied migrations; roll it back first", e.Module, module)
			case o == pos:
				applied = append(applied, e)
			}
		}
		if steps > len(applied) {
			return nil, fmt.Errorf("migration: module %s has %d applied migrations, cannot roll back %d", module, len(applied), steps)
		}
		todo := slices.Clone(applied[len(applied)-steps:])
		slices.Reverse(todo)
		for _, e := range todo {
			if e.file.down == "" {
				return nil, fmt.Errorf("migration: %s has no down file", e)
			}
		}
		var done []Status
		for _, e := range todo {
			err := m.step(ctx, conn, e.file.down, func(x database.Executor) error {
				_, err := records.Query(x).Where("module", string(e.Module)).Where("version", e.Version).Delete(ctx)
				return err
			})
			if err != nil {
				return done, fmt.Errorf("migration: roll back %s: %w", e, err)
			}
			e.State, e.AppliedAt = Pending, time.Time{}
			done = append(done, e.Status)
		}
		return done, nil
	})
}

// Status lists every migration in run order, including the anomalies that make Up and Rollback refuse to run.
// It creates the cluvarc_migrations table if it does not exist yet.
func (m *Migrator) Status(ctx context.Context) ([]Status, error) {
	return m.session(ctx, func(_ *sql.Conn, entries []entry) ([]Status, error) {
		out := make([]Status, len(entries))
		for i, e := range entries {
			out[i] = e.Status
		}
		return out, nil
	})
}

// session runs fn on one connection that holds the migration lock, with the current state of every migration.
func (m *Migrator) session(ctx context.Context, fn func(conn *sql.Conn, entries []entry) ([]Status, error)) ([]Status, error) {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("migration: connect: %w", err)
	}
	if m.db.Dialect() == database.SQLite {
		defer conn.Close()
	} else {
		// Discarding the connection ends the database session, which releases the lock even when ctx is canceled.
		defer conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	if err := lock(ctx, conn, m.db.Dialect()); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, createTable); err != nil {
		return nil, fmt.Errorf("migration: create cluvarc_migrations: %w", err)
	}
	recs, err := records.Query(executor{conn, m.db.Dialect()}).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("migration: %w", err)
	}
	entries, err := m.inspect(recs)
	if err != nil {
		return nil, err
	}
	return fn(conn, entries)
}

// pgLock is "cluvarc" in ASCII; advisory locks are per database.
const pgLock = "SELECT pg_advisory_lock(27985274447426147)"

// mysqlLock names the lock after the database, since MySQL lock names are server-wide; -1 waits until ctx is canceled.
const mysqlLock = "SELECT GET_LOCK(LEFT(CONCAT('cluvarc_migrations.', DATABASE()), 64), -1)"

// lock keeps other migrators out until the session ends; SQLite has no such lock, so run one migrator at a time there.
func lock(ctx context.Context, conn *sql.Conn, d *database.Dialect) error {
	switch d {
	case database.Postgres:
		if _, err := conn.ExecContext(ctx, pgLock); err != nil {
			return fmt.Errorf("migration: lock: %w", err)
		}
	case database.MySQL:
		var got sql.NullInt64
		if err := conn.QueryRowContext(ctx, mysqlLock).Scan(&got); err != nil {
			return fmt.Errorf("migration: lock: %w", err)
		}
		if got.Int64 != 1 {
			return errors.New("migration: lock: GET_LOCK failed")
		}
	}
	return nil
}

// inspect pairs the files with the applied records and works out each state, sorted in run order.
func (m *Migrator) inspect(recs []record) ([]entry, error) {
	applied := make(map[cluvarc.ModuleID]map[int64]record)
	latest := make(map[cluvarc.ModuleID]int64)
	for _, r := range recs {
		mod := cluvarc.ModuleID(r.Module)
		if applied[mod] == nil {
			applied[mod] = make(map[int64]record)
		}
		applied[mod][r.Version] = r
		latest[mod] = max(latest[mod], r.Version)
	}
	var out []entry
	for _, mod := range m.modules {
		for _, f := range m.files[mod] {
			e := entry{Status: Status{Module: mod, Version: f.version, Name: f.name, State: Pending}, file: f}
			r, ok := applied[mod][f.version]
			switch {
			case ok:
				delete(applied[mod], f.version)
				e.State = Applied
				if r.Checksum != f.checksum {
					e.State = Modified
				}
			case f.version < latest[mod]:
				e.State = OutOfOrder
			}
			if ok {
				t, err := appliedAt(r)
				if err != nil {
					return nil, err
				}
				e.AppliedAt = t
			}
			out = append(out, e)
		}
	}
	for mod, rs := range applied {
		for _, r := range rs {
			t, err := appliedAt(r)
			if err != nil {
				return nil, err
			}
			out = append(out, entry{Status: Status{Module: mod, Version: r.Version, Name: r.Name, State: Missing, AppliedAt: t}})
		}
	}
	slices.SortFunc(out, func(a, b entry) int {
		return cmp.Or(cmp.Compare(m.order(a.Module), m.order(b.Module)), cmp.Compare(a.Module, b.Module), cmp.Compare(a.Version, b.Version))
	})
	return out, nil
}

func appliedAt(r record) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, r.AppliedAt)
	if err != nil {
		return t, fmt.Errorf("migration: record %s %d has an invalid applied_at %q", r.Module, r.Version, r.AppliedAt)
	}
	return t, nil
}

// order is the position of the module's source; modules without a source sort last.
func (m *Migrator) order(mod cluvarc.ModuleID) int {
	if i := slices.Index(m.modules, mod); i >= 0 {
		return i
	}
	return len(m.modules)
}

func problems(entries []entry) error {
	var errs []error
	for _, e := range entries {
		switch e.State {
		case Modified:
			errs = append(errs, fmt.Errorf("%s was changed after it was applied; restore it and add a new migration instead", e))
		case Missing:
			errs = append(errs, fmt.Errorf("%s was applied but its file is gone; restore the file", e))
		case OutOfOrder:
			errs = append(errs, fmt.Errorf("%s is older than an applied migration of its module; give it a newer timestamp", e))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("migration: refusing to run:\n%w", errors.Join(errs...))
	}
	return nil
}

func filter(entries []entry, keep func(entry) bool) []entry {
	var out []entry
	for _, e := range entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

func (m *Migrator) apply(ctx context.Context, conn *sql.Conn, todo []entry) ([]Status, error) {
	// An up file with nothing but comments is almost always an unfinished stub, and applying it would lock its checksum.
	for _, e := range todo {
		if !hasStatements(e.file.up) {
			return nil, fmt.Errorf("migration: %s has no SQL statements, only comments; write it before running it", e)
		}
	}
	var done []Status
	for _, e := range todo {
		now := time.Now().UTC().Truncate(time.Second)
		rec := record{Module: string(e.Module), Version: e.Version, Name: e.Name, Checksum: e.file.checksum, AppliedAt: now.Format(time.RFC3339)}
		if err := m.step(ctx, conn, e.file.up, func(x database.Executor) error { return records.Insert(ctx, x, &rec) }); err != nil {
			return done, fmt.Errorf("migration: apply %s: %w", e, err)
		}
		e.State, e.AppliedAt = Applied, now
		done = append(done, e.Status)
	}
	return done, nil
}

// hasStatements reports whether script has a line that is neither blank nor a -- comment.
func hasStatements(script string) bool {
	for line := range strings.Lines(script) {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "--") {
			return true
		}
	}
	return false
}

// step runs script and then bookkeep, in one transaction where the database can roll back schema changes.
func (m *Migrator) step(ctx context.Context, conn *sql.Conn, script string, bookkeep func(database.Executor) error) error {
	d := m.db.Dialect()
	if !d.TransactionalDDL() {
		if _, err := conn.ExecContext(ctx, script); err != nil {
			return fmt.Errorf("%w; %s commits schema changes at once, so part of the script may have run: check the database before retrying", err, d.Name())
		}
		if err := bookkeep(executor{conn, d}); err != nil {
			return fmt.Errorf("the script ran but cluvarc_migrations was not updated: %w", err)
		}
		return nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}
	if err := bookkeep(executor{tx, d}); err != nil {
		return err
	}
	return tx.Commit()
}
