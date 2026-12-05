package database

import (
	"regexp"
	"strconv"
	"strings"
)

// Dialect describes the SQL differences between the supported databases.
type Dialect struct {
	name             string
	quote            byte
	numbered         bool
	returning        bool
	transactionalDDL bool
}

// Supported dialects; pass one of them to New as it is, never a copy.
var (
	Postgres = &Dialect{name: "postgres", quote: '"', numbered: true, returning: true, transactionalDDL: true}
	MySQL    = &Dialect{name: "mysql", quote: '`'}
	SQLite   = &Dialect{name: "sqlite", quote: '"', returning: true, transactionalDDL: true}
)

// Name returns the dialect name: postgres, mysql or sqlite.
func (d *Dialect) Name() string { return d.name }

// Placeholder returns the n-th bind parameter, counting from 1, such as $1 for PostgreSQL and ? otherwise.
func (d *Dialect) Placeholder(n int) string {
	if d.numbered {
		return "$" + strconv.Itoa(n)
	}
	return "?"
}

// TransactionalDDL reports whether schema changes inside a transaction are rolled back with it; MySQL commits them immediately.
func (d *Dialect) TransactionalDDL() bool { return d.transactionalDDL }

// quoteTo writes a validated identifier with each dot-separated part quoted.
func (d *Dialect) quoteTo(b *strings.Builder, ident string) {
	for i, part := range strings.Split(ident, ".") {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteByte(d.quote)
		b.WriteString(part)
		b.WriteByte(d.quote)
	}
}

// Identifiers are limited to characters that need no escaping, so quoting can never be broken out of.
// Quoting keeps the case, so a name must match the schema exactly; lowercase names behave the same everywhere.
var (
	identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	tablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}(\.[A-Za-z_][A-Za-z0-9_]{0,62})?$`)
)
