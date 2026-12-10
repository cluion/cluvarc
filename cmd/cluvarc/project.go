package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cluion/cluvarc/internal/modcheck"
	"github.com/cluion/cluvarc/internal/scaffold"
)

func runNew(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	module := fs.String("module", "", "Go module path; the directory name by default")
	db := fs.String("db", scaffold.Databases[0], "database")
	framework := fs.String("framework", "", "local cluvarc checkout to use instead of the published module")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("%w: new needs one directory", errUsage)
	}
	if !slices.Contains(scaffold.Databases, *db) {
		return fmt.Errorf("%w: --db must be one of %s", errUsage, strings.Join(scaffold.Databases, ", "))
	}
	dir := rest[0]
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	p := scaffold.Project{
		Name:      filepath.Base(abs),
		Module:    *module,
		DB:        *db,
		Version:   version(),
		Timestamp: time.Now().UTC().Format("20060102150405"),
	}
	if p.Module == "" {
		p.Module = p.Name
	}
	if *framework != "" {
		abs, err := filepath.Abs(*framework)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(abs, "go.mod")); err != nil {
			return fmt.Errorf("--framework %s is not a cluvarc checkout: %w", *framework, err)
		}
		// The replaced module needs a version in go.mod, but it is never fetched.
		p.Replace, p.Version = abs, "v0.0.0"
	} else if p.Version == "(devel)" {
		return errors.New("this cluvarc was built from source and has no version to require; pass --framework with the path of that source checkout")
	}

	files, err := scaffold.New(dir, p)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "created %s with %d files\n", dir, len(files))
	tidy := exec.CommandContext(ctx, "go", "mod", "tidy")
	tidy.Dir, tidy.Stdout, tidy.Stderr = dir, stderr, stderr
	if err := tidy.Run(); err != nil {
		return fmt.Errorf("go mod tidy in %s: %w; fix the problem and run it again there", dir, err)
	}
	fmt.Fprintf(stdout, "\nnext:\n  cd %s\n", dir)
	if p.DB != "sqlite" {
		fmt.Fprintln(stdout, "  cp .env.example .env    # then set DATABASE_URL to your database")
	}
	fmt.Fprintln(stdout, "  cluvarc migrate up\n  cluvarc dev")
	return nil
}

func runMake(_ context.Context, args []string, stdout, _ io.Writer) error {
	fs := flag.NewFlagSet("make", flag.ContinueOnError)
	module := fs.String("module", "", "module the file belongs to")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return fmt.Errorf("%w: make needs a kind and a name; kinds are %s", errUsage, strings.Join(scaffold.Kinds, ", "))
	}
	if _, err := os.Stat("go.mod"); err != nil {
		return errors.New("no go.mod here; run cluvarc make in the project's root directory")
	}
	kind, name := rest[0], rest[1]
	if !slices.Contains(scaffold.Kinds, kind) {
		return fmt.Errorf("%w: unknown kind %q; kinds are %s", errUsage, kind, strings.Join(scaffold.Kinds, ", "))
	}
	files, err := scaffold.Make(".", kind, name, *module, time.Now())
	for _, f := range files {
		fmt.Fprintln(stdout, "created", f)
	}
	if err != nil {
		return err
	}
	pkg := strings.Split(files[0], "/")[1]
	switch {
	case kind == "module":
		fmt.Fprintf(stdout, "\nregister it in bootstrap/app.go, for example:\n"+
			"  %[1]sModule := %[1]s.New(db)\n  router.Group(\"/%[1]s\", %[1]sModule.Routes)\n  a.Register(..., %[1]sModule, ...)\n", pkg)
	case kind == "migration" && slices.Contains(files, "modules/"+pkg+"/migrations.go"):
		fmt.Fprintf(stdout, "\nadd %sModule.Migrations() to migration.New in bootstrap/app.go\n", pkg)
	case kind == "controller":
		fmt.Fprintf(stdout, "\ncall the new routes function from one of the module's routes methods, such as Routes\n")
	case kind == "middleware":
		fmt.Fprintf(stdout, "\nadd the new middleware with r.Use in one of the module's routes methods\n")
	}
	return nil
}

// packages loads the packages the module commands look at, ./... by default.
func packages(ctx context.Context, args []string) ([]modcheck.Package, error) {
	if len(args) == 0 {
		args = []string{"./..."}
	}
	return modcheck.List(ctx, args...)
}

func runModuleList(ctx context.Context, args []string, stdout, _ io.Writer) error {
	pkgs, err := packages(ctx, args)
	if err != nil {
		return err
	}
	for _, m := range modcheck.Modules(pkgs) {
		fmt.Fprintf(stdout, "%s\t%s\n", m.Name, m.Path())
	}
	return nil
}

func runModuleCheck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	pkgs, err := packages(ctx, args)
	if err != nil {
		return err
	}
	vs := modcheck.Check(pkgs)
	for _, v := range vs {
		fmt.Fprintln(stdout, v)
	}
	if len(vs) > 0 {
		fmt.Fprintf(stderr, "module check: %d violation(s)\n", len(vs))
		return exitError{1}
	}
	fmt.Fprintf(stdout, "module check: ok (%d packages)\n", len(pkgs))
	return nil
}

// runModuleGraph prints one line per dependency, qualified by project when the packages span several.
func runModuleGraph(ctx context.Context, args []string, stdout, _ io.Writer) error {
	pkgs, err := packages(ctx, args)
	if err != nil {
		return err
	}
	roots := map[string]bool{}
	for _, m := range modcheck.Modules(pkgs) {
		roots[m.Root] = true
	}
	for _, e := range modcheck.Graph(pkgs) {
		if len(roots) > 1 {
			fmt.Fprintf(stdout, "%s: ", e.From.Root)
		}
		fmt.Fprintf(stdout, "%s -> %s\n", e.From.Name, e.To.Name)
	}
	return nil
}
