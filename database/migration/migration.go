// Package migration runs each module's SQL migrations, module by module in the order the sources are given to New.
// Files are named like 20261205143000_create_users.up.sql and 20261205143000_create_users.down.sql.
// Applied migrations are recorded in the cluvarc_migrations table with a SHA-256 checksum of the up file.
// Up and Rollback refuse to run while an applied file was modified or deleted, or a new file is older than an applied one.
// A file may hold several statements; with MySQL that needs multiStatements=true in the DSN.
package migration

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
)

// Source is the migrations of one module, usually an embed.FS directory.
type Source struct {
	Module cluvarc.ModuleID
	FS     fs.FS
	Dir    string
}

type file struct {
	version  int64
	name     string
	up       string
	down     string
	checksum string
}

// Migrator applies and rolls back migrations; build it with New.
type Migrator struct {
	db      *database.DB
	modules []cluvarc.ModuleID
	files   map[cluvarc.ModuleID][]*file
}

// fileName is version_name.direction.sql, where version is a UTC timestamp such as 20261205143000.
var fileName = regexp.MustCompile(`^(\d{14})_([a-z0-9_]{1,200})\.(up|down)\.sql$`)

const timestampLayout = "20060102150405"

// New reads every source up front, so a malformed file fails before anything runs.
// Sources run in the order given: put a source after the sources of the tables its migrations reference.
// Files other than .sql are ignored; a .sql file with a malformed name is an error.
func New(db *database.DB, sources ...Source) (*Migrator, error) {
	if db == nil {
		return nil, errors.New("migration: New requires a database")
	}
	m := &Migrator{db: db, files: make(map[cluvarc.ModuleID][]*file)}
	for _, src := range sources {
		if src.Module == "" || src.FS == nil {
			return nil, errors.New("migration: a source needs a Module and an FS")
		}
		if _, dup := m.files[src.Module]; dup {
			return nil, fmt.Errorf("migration: module %s has two sources", src.Module)
		}
		files, err := readSource(src)
		if err != nil {
			return nil, fmt.Errorf("migration: module %s: %w", src.Module, err)
		}
		m.modules = append(m.modules, src.Module)
		m.files[src.Module] = files
	}
	return m, nil
}

func readSource(src Source) ([]*file, error) {
	dir := src.Dir
	if dir == "" {
		dir = "."
	}
	entries, err := fs.ReadDir(src.FS, dir)
	if err != nil {
		return nil, err
	}
	byVersion := make(map[int64]*file)
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".sql" {
			continue
		}
		match := fileName.FindStringSubmatch(e.Name())
		if match == nil {
			return nil, fmt.Errorf("%s: name must look like 20261205143000_create_users.up.sql", e.Name())
		}
		if _, err := time.Parse(timestampLayout, match[1]); err != nil {
			return nil, fmt.Errorf("%s: %s is not a valid timestamp", e.Name(), match[1])
		}
		version, _ := strconv.ParseInt(match[1], 10, 64)
		content, err := fs.ReadFile(src.FS, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(content)) == 0 {
			return nil, fmt.Errorf("%s: file is empty", e.Name())
		}
		f := byVersion[version]
		if f == nil {
			f = &file{version: version, name: match[2]}
			byVersion[version] = f
		} else if f.name != match[2] {
			return nil, fmt.Errorf("version %d is used by both %s and %s", version, f.name, match[2])
		}
		if match[3] == "up" {
			sum := sha256.Sum256(content)
			f.up, f.checksum = string(content), hex.EncodeToString(sum[:])
		} else {
			f.down = string(content)
		}
	}
	files := make([]*file, 0, len(byVersion))
	for _, f := range byVersion {
		if f.up == "" {
			return nil, fmt.Errorf("%d_%s.down.sql has no up file", f.version, f.name)
		}
		files = append(files, f)
	}
	slices.SortFunc(files, func(a, b *file) int { return cmp.Compare(a.version, b.version) })
	return files, nil
}
