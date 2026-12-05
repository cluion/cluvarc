package modcheck

import (
	"slices"
	"testing"
)

func TestCheckRules(t *testing.T) {
	const root = "example.com/shop"
	const m = root + "/modules/"
	tests := []struct {
		name      string
		pkg, imp  string
		violation bool
	}{
		{"module imports other module root", m + "order", m + "user", true},
		{"module imports other module internal", m + "order", m + "user/internal/store", true},
		{"module imports other contract", m + "order", m + "user/usercontract", false},
		{"module imports other contract subpackage", m + "order", m + "user/usercontract/events", false},
		{"module imports own internal", m + "order", m + "order/internal/pricing", false},
		{"internal imports own module", m + "order/internal/pricing", m + "order", false},
		{"similar module name is a different module", m + "userx", m + "user", true},
		{"contract imports own implementation", m + "user/usercontract", m + "user", true},
		{"contract imports other implementation", m + "user/usercontract", m + "order", true},
		{"contract imports other contract", m + "user/usercontract", m + "order/ordercontract", false},
		{"bootstrap imports module", root + "/bootstrap", m + "user", false},
		{"cmd imports module", root + "/cmd/api", m + "user", false},
		{"shared package imports module", root + "/config", m + "user", true},
		{"shared package imports contract", root + "/config", m + "user/usercontract", true},
		{"project root imports module", root, m + "user", true},
		{"module imports stdlib", m + "order", "context", false},
		{"module imports external modules path", m + "order", "other.com/lib/modules/foo", false},
		{"external package outside project", "other.com/x", m + "user", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := check(tt.pkg, tt.imp) != ""; got != tt.violation {
				t.Fatalf("check(%q, %q) violation = %v, want %v", tt.pkg, tt.imp, got, tt.violation)
			}
		})
	}
}

func TestCheckIncludesTestImportsOnce(t *testing.T) {
	const m = "example.com/shop/modules/"
	// user appears in both Imports and TestImports but is reported once.
	// The external test package importing order itself is allowed.
	vs := Check([]Package{{
		ImportPath:   m + "order",
		Imports:      []string{"context", m + "user"},
		TestImports:  []string{m + "user"},
		XTestImports: []string{m + "order", m + "product"},
	}})
	if len(vs) != 2 || vs[0].Import != m+"product" || vs[1].Import != m+"user" {
		t.Fatalf("violations = %v, want product and user once each", vs)
	}
}

func TestModulesAndGraph(t *testing.T) {
	pkgs := []Package{
		{ImportPath: "shop/bootstrap", Imports: []string{"shop/modules/order", "shop/modules/user"}},
		{ImportPath: "shop/modules/user", Imports: []string{"context"}},
		{ImportPath: "shop/modules/user/usercontract"},
		{ImportPath: "shop/modules/order", Imports: []string{"shop/modules/user/usercontract", "shop/modules/billing/billingcontract"}, TestImports: []string{"shop/modules/audit/auditcontract"}},
		{ImportPath: "shop/modules/order/internal/report", Imports: []string{"shop/modules/user/usercontract"}},
		{ImportPath: "shop/modules/billing/billingcontract"},
		{ImportPath: "other/modules/user"},
	}
	var names []string
	for _, m := range Modules(pkgs) {
		names = append(names, m.Path())
	}
	if want := []string{"other/modules/user", "shop/modules/billing", "shop/modules/order", "shop/modules/user"}; !slices.Equal(names, want) {
		t.Errorf("Modules = %v, want %v", names, want)
	}
	var edges []string
	for _, e := range Graph(pkgs) {
		edges = append(edges, e.From.Name+" -> "+e.To.Name)
	}
	// Test imports are not dependencies, and an import from a module's subpackage counts once.
	if want := []string{"order -> billing", "order -> user"}; !slices.Equal(edges, want) {
		t.Errorf("Graph = %v, want %v", edges, want)
	}
}
