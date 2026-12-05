// Package modcheck checks Cluvarc module boundary rules using static import relationships.
package modcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
)

// Package holds the go list fields needed for the check.
type Package struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

// Violation is an import that breaks a module boundary.
type Violation struct {
	Package string
	Import  string
	Reason  string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s imports %s: %s", v.Package, v.Import, v.Reason)
}

// List runs go list in the current directory and returns the packages matching patterns.
func List(ctx context.Context, patterns ...string) ([]Package, error) {
	args := append([]string{"list", "-json=ImportPath,Imports,TestImports,XTestImports"}, patterns...)
	cmd := exec.CommandContext(ctx, "go", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("modcheck: go list: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var pkgs []Package
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p Package
		err := dec.Decode(&p)
		if errors.Is(err, io.EOF) {
			return pkgs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("modcheck: decode go list output: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// Check returns the imports, including those from test files, that break these rules:
//  1. A module may import another module only through its contract package modules/<name>/<name>contract.
//  2. A contract package must not import any module implementation, including its own module.
//  3. Outside modules/, only bootstrap and cmd may import modules.
func Check(pkgs []Package) []Violation {
	var vs []Violation
	for _, p := range pkgs {
		imports := slices.Concat(p.Imports, p.TestImports, p.XTestImports)
		slices.Sort(imports)
		for _, imp := range slices.Compact(imports) {
			if reason := check(p.ImportPath, imp); reason != "" {
				vs = append(vs, Violation{Package: p.ImportPath, Import: imp, Reason: reason})
			}
		}
	}
	return vs
}

const modulesDir = "/modules/"

// location describes where a package sits under the project's modules/ directory.
type location struct {
	root   string // import path of the project root, the directory above modules/
	module string // module name; empty if the package is not under modules/
	rest   string // path inside the module; empty for the module's root package
}

func locate(path string) location {
	i := strings.LastIndex(path, modulesDir)
	if i < 0 {
		return location{}
	}
	module, rest, _ := strings.Cut(path[i+len(modulesDir):], "/")
	return location{root: path[:i], module: module, rest: rest}
}

func (l location) isContract() bool {
	c := l.module + "contract"
	return l.rest == c || strings.HasPrefix(l.rest, c+"/")
}

func check(pkg, imp string) string {
	to := locate(imp)
	if to.module == "" {
		return ""
	}
	from := locate(pkg)
	switch {
	case from.module == "":
		if pkg != to.root && !strings.HasPrefix(pkg, to.root+"/") {
			return "" // a different project
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(pkg, to.root), "/")
		if rel == "bootstrap" || strings.HasPrefix(rel, "bootstrap/") || strings.HasPrefix(rel, "cmd/") {
			return ""
		}
		return "only bootstrap and cmd may import modules"
	case from.root != to.root:
		return ""
	case from.isContract() && !to.isContract():
		return "contract packages must not import module implementations"
	case from.module != to.module && !to.isContract():
		return fmt.Sprintf("modules may only import another module's contract package (%s/modules/%s/%scontract)",
			to.root, to.module, to.module)
	}
	return ""
}

// Module is a module of a project: the packages under modules/<Name>.
type Module struct {
	Root string // import path of the project root
	Name string
}

// Path returns the module's import path.
func (m Module) Path() string { return m.Root + "/modules/" + m.Name }

// Modules returns the modules the packages belong to, sorted by path.
func Modules(pkgs []Package) []Module {
	var mods []Module
	for _, p := range pkgs {
		if l := locate(p.ImportPath); l.module != "" {
			mods = append(mods, Module{Root: l.root, Name: l.module})
		}
	}
	slices.SortFunc(mods, func(a, b Module) int { return strings.Compare(a.Path(), b.Path()) })
	return slices.Compact(mods)
}

// Edge says that module From imports the contract of module To.
type Edge struct {
	From, To Module
}

// Graph returns which modules use which, from the non-test imports, sorted.
func Graph(pkgs []Package) []Edge {
	var edges []Edge
	for _, p := range pkgs {
		from := locate(p.ImportPath)
		if from.module == "" {
			continue
		}
		for _, imp := range p.Imports {
			to := locate(imp)
			if to.module != "" && to.root == from.root && to.module != from.module {
				edges = append(edges, Edge{Module{from.root, from.module}, Module{to.root, to.module}})
			}
		}
	}
	slices.SortFunc(edges, func(a, b Edge) int {
		return strings.Compare(a.From.Path()+" "+a.To.Path(), b.From.Path()+" "+b.To.Path())
	})
	return slices.Compact(edges)
}
