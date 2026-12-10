package scaffold

import (
	"bytes"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNames(t *testing.T) {
	for _, tt := range []struct {
		in, suffix string
		want       names
	}{
		{"user", "", names{Name: "User", Lower: "user", Snake: "user", Kebab: "user", Words: "user"}},
		{"UserProfile", "", names{Name: "UserProfile", Lower: "userProfile", Snake: "user_profile", Kebab: "user-profile", Words: "user profile"}},
		{"user_profile", "", names{Name: "UserProfile", Lower: "userProfile", Snake: "user_profile", Kebab: "user-profile", Words: "user profile"}},
		{"HTTPClient", "", names{Name: "HTTPClient", Lower: "httpClient", Snake: "http_client", Kebab: "http-client", Words: "http client"}},
		{"UserController", "Controller", names{Name: "User", Lower: "user", Snake: "user", Kebab: "user", Words: "user"}},
		{"Controller", "Controller", names{Name: "Controller", Lower: "controller", Snake: "controller", Kebab: "controller", Words: "controller"}},
		{"order2Item", "", names{Name: "Order2Item", Lower: "order2Item", Snake: "order2_item", Kebab: "order2-item", Words: "order2 item"}},
	} {
		if got, err := newNames(tt.in, tt.suffix); err != nil || got != tt.want {
			t.Errorf("newNames(%q, %q) = %+v, %v; want %+v", tt.in, tt.suffix, got, err, tt.want)
		}
	}
	for _, bad := range []string{"", "1user", "user profile", "user.profile", "../x"} {
		if _, err := newNames(bad, ""); err == nil {
			t.Errorf("newNames(%q) should fail", bad)
		}
	}
	for _, name := range []string{"type", "main", "Internal"} {
		if _, err := packageName(name); err == nil {
			t.Errorf("module name %q should be rejected", name)
		}
	}
}

func TestNewRefusesNonEmptyDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, Project{Name: "x", Module: "x", DB: "sqlite", Version: "v0.1.0", Timestamp: "20261205120000"}); err == nil {
		t.Fatal("New into a non-empty directory should fail")
	}
}

func TestNewRejectsInvalidModulePaths(t *testing.T) {
	for _, module := range []string{".", "", "my app", "a//b", "shop/", ".hidden/x", `x"y`} {
		dir := filepath.Join(t.TempDir(), "p")
		if _, err := New(dir, Project{Name: "p", Module: module, DB: "sqlite", Version: "v0.1.0", Timestamp: "20261205120000"}); err == nil {
			t.Errorf("New with module %q should fail", module)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("New with module %q wrote files", module)
		}
	}
}

func TestNewWritesTheProject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	files, err := New(dir, Project{Name: "shop", Module: "example.com/shop", DB: "postgres", Version: "v0.1.0", Timestamp: "20261205120000"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".gitignore", ".env.example", "go.mod", "storage/.gitignore", "modules/app/migrations/20261205120000_create_notes.up.sql"} {
		if !slices.Contains(files, want) {
			t.Errorf("files = %v, want %s", files, want)
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("go.mod"); !strings.Contains(got, "require github.com/cluion/cluvarc v0.1.0") || strings.Contains(got, "replace") {
		t.Errorf("go.mod =\n%s", got)
	}
	if got := read("bootstrap/app.go"); !strings.Contains(got, `"github.com/jackc/pgx/v5/stdlib"`) || !strings.Contains(got, "database.Postgres") || strings.Contains(got, "sqlite") {
		t.Errorf("bootstrap/app.go does not use PostgreSQL only:\n%s", got)
	}
	if got := read("modules/app/migrations/20261205120000_create_notes.up.sql"); !strings.HasPrefix(got, "CREATE TABLE notes (\n    id BIGSERIAL") {
		t.Errorf("migration =\n%s", got)
	}
}

func TestNewIsGofmtClean(t *testing.T) {
	for _, db := range Databases {
		dir := filepath.Join(t.TempDir(), "p")
		files, err := New(dir, Project{Name: "p", Module: "example.com/p", DB: db, Version: "v0.1.0", Timestamp: "20261205120000"})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !strings.HasSuffix(f, ".go") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				t.Fatal(err)
			}
			if formatted, err := format.Source(b); err != nil || !bytes.Equal(formatted, b) {
				t.Errorf("--db %s: %s is not gofmt-formatted (%v)", db, f, err)
			}
		}
	}
}

func TestMake(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 5, 20, 30, 0, 0, time.FixedZone("UTC+8", 8*3600))
	files, err := Make(root, "module", "Billing", "", now)
	if err != nil || !slices.Equal(files, []string{"modules/billing/module.go"}) {
		t.Fatalf("make module = %v, %v", files, err)
	}
	files, err = Make(root, "migration", "CreateInvoices", "billing", now)
	want := []string{"modules/billing/migrations.go", "modules/billing/migrations/20261205123000_create_invoices.down.sql", "modules/billing/migrations/20261205123000_create_invoices.up.sql"}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("make migration = %v, %v; want %v (the version in UTC)", files, err, want)
	}
	// A second migration in the same second takes the next free version, and does not add migrations.go again.
	files, err = Make(root, "migration", "add_totals", "billing", now)
	want = []string{"modules/billing/migrations/20261205123001_add_totals.down.sql", "modules/billing/migrations/20261205123001_add_totals.up.sql"}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("second migration = %v, %v; want %v", files, err, want)
	}
	files, err = Make(root, "controller", "InvoiceController", "billing", now)
	if err != nil || !slices.Equal(files, []string{"modules/billing/invoice_controller.go"}) {
		t.Fatalf("make controller = %v, %v", files, err)
	}

	for _, tt := range []struct{ kind, name, module, want string }{
		{"controller", "Invoice", "billing", "already exists"},
		{"module", "Billing", "", "already exists"},
		{"service", "Tax", "", "needs --module"},
		{"service", "Tax", "shipping", "module shipping not found"},
		{"module", "Tax", "billing", "takes no --module"},
		{"widget", "Tax", "billing", "unknown kind"},
		{"model", "UserTest", "billing", "go build ignores"},
		{"model", "PayLinux", "billing", "go build ignores"},
		{"module", "main", "", "treats a main package"},
	} {
		if _, err := Make(root, tt.kind, tt.name, tt.module, now); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("make %s %s --module=%s = %v, want an error containing %q", tt.kind, tt.name, tt.module, err, tt.want)
		}
	}
}
