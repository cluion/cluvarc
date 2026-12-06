// Package scaffold writes new projects and module files from the templates the cluvarc tool embeds.
package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"go/build"
	"go/format"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"
)

//go:embed templates
var templates embed.FS

// Databases lists the databases a new project can use; the first is the default.
var Databases = []string{"sqlite", "postgres", "mysql"}

// Project describes a new project.
type Project struct {
	// Name is the project's directory name.
	Name string
	// Module is the Go module path.
	Module string
	// DB is one of Databases.
	DB string
	// Version is the cluvarc version the project requires.
	Version string
	// Replace is a local cluvarc checkout to use instead of the published module, or empty.
	Replace string
	// Timestamp is the version of the first migration, in UTC as yyyymmddhhmmss.
	Timestamp string
}

// renames maps template names to the dot files they create; embed skips files whose names start with a dot.
var renames = map[string]string{"gitignore": ".gitignore", "env.example": ".env.example"}

// modulePath matches a Go module path: elements of letters, digits and -._~ separated by slashes, none starting or ending with a dot.
var modulePath = regexp.MustCompile(`^[\w~-]([\w.~-]*[\w~-])?(/[\w~-]([\w.~-]*[\w~-])?)*$`)

// New writes the project into dir, which must be empty or not exist, and returns the files it wrote relative to dir.
func New(dir string, p Project) ([]string, error) {
	if !modulePath.MatchString(p.Module) {
		return nil, fmt.Errorf("invalid module path %q: use letters, digits and -._~ in elements separated by /, such as example.com/shop", p.Module)
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty", dir)
	}
	var files []string
	err = fs.WalkDir(templates, "templates/new", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(name, "templates/new/"), ".tmpl")
		if dot, ok := renames[path.Base(rel)]; ok {
			rel = path.Join(path.Dir(rel), dot)
		}
		rel = strings.Replace(rel, "TIMESTAMP", p.Timestamp, 1)
		if err := write(filepath.Join(dir, filepath.FromSlash(rel)), name, p); err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	return files, err
}

// Kinds lists what Make creates.
var Kinds = []string{"module", "migration", "controller", "service", "model", "middleware"}

// suffixes are dropped from names, so "make controller UserController" gives user_controller.go, not user_controller_controller.go.
var suffixes = map[string]string{"controller": "Controller", "service": "Service", "middleware": "Middleware"}

// Make creates the files for an item of kind in the project at root and returns them relative to root.
// module names the module the item belongs to; a module itself needs none.
// It never overwrites a file, and a migration's version is now in UTC.
func Make(root, kind, name, module string, now time.Time) ([]string, error) {
	n, err := newNames(name, suffixes[kind])
	if err != nil {
		return nil, err
	}
	if kind == "module" {
		if module != "" {
			return nil, errors.New("make module takes no --module")
		}
		module = name
	} else if module == "" {
		return nil, fmt.Errorf("make %s needs --module", kind)
	}
	if n.Package, err = packageName(module); err != nil {
		return nil, err
	}
	dir := path.Join("modules", n.Package)
	if kind != "module" {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "module.go")); err != nil {
			return nil, fmt.Errorf("module %s not found: %s/module.go does not exist; create it with \"cluvarc make module %s\"", n.Package, dir, n.Package)
		}
	}

	// Each output file maps to the template that fills it.
	out := map[string]string{}
	switch kind {
	case "module":
		out[dir+"/module.go"] = "module.go"
	case "migration":
		// Two migrations made in the same second would share a version, which the migrator refuses, so take the next free second.
		existing, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir), "migrations"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		taken := func(version string) bool {
			return slices.ContainsFunc(existing, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), version+"_") })
		}
		at := now.UTC()
		for taken(at.Format("20060102150405")) {
			at = at.Add(time.Second)
		}
		version := at.Format("20060102150405")
		out[dir+"/migrations/"+version+"_"+n.Snake+".up.sql"] = "migration.up.sql"
		out[dir+"/migrations/"+version+"_"+n.Snake+".down.sql"] = "migration.down.sql"
		// A module that already has migrations has wired them up; adding migrations.go again would not compile.
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "migrations")); errors.Is(err, fs.ErrNotExist) {
			out[dir+"/migrations.go"] = "migrations.go"
		}
	case "controller", "service", "middleware":
		out[dir+"/"+n.Snake+"_"+kind+".go"] = kind + ".go"
	case "model":
		file := n.Snake + ".go"
		if buildIgnored(file) {
			return nil, fmt.Errorf("make model %s would write %s, which go build ignores on some platforms; choose another name", name, file)
		}
		out[dir+"/"+file] = "model.go"
	default:
		return nil, fmt.Errorf("unknown kind %q; make creates %s", kind, strings.Join(Kinds, ", "))
	}

	for rel := range out {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			return nil, fmt.Errorf("%s already exists", rel)
		}
	}
	var files []string
	for _, rel := range slices.Sorted(maps.Keys(out)) {
		if err := write(filepath.Join(root, filepath.FromSlash(rel)), "templates/make/"+out[rel]+".tmpl", n); err != nil {
			return files, err
		}
		files = append(files, rel)
	}
	return files, nil
}

// write renders the template at name into a new file at dst.
func write(dst, name string, data any) error {
	t, err := template.New(path.Base(name)).Option("missingkey=error").ParseFS(templates, name)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return fmt.Errorf("render %s: %w", name, err)
	}
	src := b.Bytes()
	if strings.HasSuffix(dst, ".go") {
		if src, err = format.Source(src); err != nil {
			return fmt.Errorf("format %s: %w", name, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(src)
	return errors.Join(err, f.Close())
}

// buildIgnored reports whether go build skips the file name on some platform: a test file, or one ending in an OS or architecture such as _linux.
func buildIgnored(name string) bool {
	if strings.HasSuffix(name, "_test.go") {
		return true
	}
	// A context for no real platform matches no OS or architecture suffix; the file's content is never read from disk.
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH = "none", "none"
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("package p\n")), nil }
	ok, err := ctx.MatchFile(".", name)
	return err != nil || !ok
}
