package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// cluvarc runs the tool in the current directory and returns its exit code and output.
func cluvarc(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// must runs the tool and fails the test unless it succeeds.
func must(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := cluvarc(t, args...)
	if code != 0 {
		t.Fatalf("cluvarc %s = %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

func edit(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(old)) {
		t.Fatalf("%s does not contain %q", path, old)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNewProjectWorkflow follows a new user: create a project, migrate, test, add a module as the tool's hints say, build and run the release.
func TestNewProjectWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a generated project")
	}
	framework, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Dependencies come from the module cache, as they do for the framework's own tests.
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Chdir(t.TempDir())

	must(t, "new", "shop", "--module", "example.com/shop", "--framework", framework)
	if code, _, _ := cluvarc(t, "new", "shop", "--framework", framework); code != 1 {
		t.Errorf("new into an existing project = %d, want 1", code)
	}
	// A directory name that is not a module path needs --module, and nothing is written without one.
	if code, _, _ := cluvarc(t, "new", "my shop", "--framework", framework); code != 1 {
		t.Errorf("new with a space in the directory name = %d, want 1", code)
	}
	if _, err := os.Stat("my shop"); err == nil {
		t.Error("a failed new left files behind")
	}
	// new . names the project after the current directory.
	if err := os.Mkdir("notes", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir("notes")
	must(t, "new", ".", "--framework", framework)
	if b, err := os.ReadFile("go.mod"); err != nil || !strings.HasPrefix(string(b), "module notes\n") {
		t.Errorf("go.mod after new . = %q, %v", b, err)
	}
	t.Chdir("../shop")

	if out := must(t, "migrate", "up"); !strings.Contains(out, "applied app ") || !strings.Contains(out, "_create_notes") {
		t.Errorf("migrate up = %q", out)
	}
	if out := must(t, "test"); !strings.Contains(out, "ok  \texample.com/shop/bootstrap") {
		t.Errorf("test = %q", out)
	}

	// Add a module and follow the hints the tool prints.
	hint := must(t, "make", "module", "Billing")
	for _, want := range []string{"billingModule := billing.New(db)", `router.Group("/billing", billingModule.Routes)`} {
		if !strings.Contains(hint, want) {
			t.Errorf("make module hint %q lacks %q", hint, want)
		}
	}
	out := must(t, "make", "migration", "create_invoices", "--module=billing")
	if !strings.Contains(out, "add billingModule.Migrations() to migration.New") {
		t.Errorf("make migration hint = %q", out)
	}
	must(t, "make", "controller", "InvoiceController", "--module", "billing")
	for _, kind := range []string{"service", "model", "middleware"} {
		must(t, "make", kind, "Invoice", "--module=billing")
	}
	migrations, err := filepath.Glob("modules/billing/migrations/*_create_invoices.*.sql")
	if err != nil || len(migrations) != 2 {
		t.Fatalf("migration files = %v, %v", migrations, err)
	}
	for _, f := range migrations {
		sql := "CREATE TABLE invoices (id INTEGER PRIMARY KEY)"
		if strings.HasSuffix(f, ".down.sql") {
			sql = "DROP TABLE invoices"
		}
		if err := os.WriteFile(f, []byte(sql), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The routes go under two prefixes, as getting-started shows, and the middleware reaches the module through m.
	edit(t, "modules/billing/module.go", "func (m *Module) Routes(r *web.Router) {}",
		"func (m *Module) Routes(r *web.Router) { r.Use(m.InvoiceMiddleware); m.invoiceRoutes(r) }\n\nfunc (m *Module) AdminRoutes(r *web.Router) { m.invoiceRoutes(r) }")
	edit(t, "bootstrap/app.go", `"example.com/shop/modules/app"`, "\"example.com/shop/modules/app\"\n\t\"example.com/shop/modules/billing\"")
	edit(t, "bootstrap/app.go", "home := app.New(db)", "home := app.New(db)\n\tbillingModule := billing.New(db)")
	edit(t, "bootstrap/app.go", "migration.New(db, home.Migrations())", "migration.New(db, home.Migrations(), billingModule.Migrations())")
	edit(t, "bootstrap/app.go", "home.Routes(router)", "home.Routes(router)\n\trouter.Group(\"/billing\", billingModule.Routes)\n\trouter.Group(\"/admin\", func(r *web.Router) { r.Group(\"/billing\", billingModule.AdminRoutes) })")
	edit(t, "bootstrap/app.go", "a.Register(db, home, server)", "a.Register(db, home, billingModule, server)")

	if out := must(t, "migrate", "up"); !strings.Contains(out, "applied billing ") {
		t.Errorf("migrate up after adding billing = %q", out)
	}
	if out := must(t, "route", "list"); !strings.Contains(out, "GET   /billing/invoice\n") || !strings.Contains(out, "GET   /admin/billing/invoice\n") {
		t.Errorf("route list = %q", out)
	}
	if out := must(t, "module", "list"); out != "app\texample.com/shop/modules/app\nbilling\texample.com/shop/modules/billing\n" {
		t.Errorf("module list = %q", out)
	}
	must(t, "module", "check")
	if out := must(t, "module", "graph"); out != "" {
		t.Errorf("module graph of independent modules = %q", out)
	}
	must(t, "test", "--module", "billing")

	// A bad route stops serve and route list, while migrations still run.
	edit(t, "bootstrap/app.go", "home.Routes(router)\n", "home.Routes(router)\n\trouter.Get(\"/health\", nil)\n")
	must(t, "migrate", "status")
	for _, args := range [][]string{{"serve"}, {"route", "list"}} {
		if code, _, errOut := cluvarc(t, args...); code != 1 || errOut != "app"+exe(runtime.GOOS)+": web: GET /health: nil handler\n" {
			t.Errorf("cluvarc %s with a bad route = %d %q, want 1 and the route error as text", strings.Join(args, " "), code, errOut)
		}
	}
	edit(t, "bootstrap/app.go", "\trouter.Get(\"/health\", nil)\n", "")

	for _, tt := range []struct {
		args []string
		code int
	}{
		{[]string{"make", "widget", "Tax", "--module=billing"}, 2},
		{[]string{"make", "service", "Invoice", "--module=billing"}, 1},
		{[]string{"migrate", "down"}, 2},
		{[]string{"nope"}, 2},
		{[]string{"build", "extra"}, 2},
	} {
		if code, _, _ := cluvarc(t, tt.args...); code != tt.code {
			t.Errorf("cluvarc %s = %d, want %d", strings.Join(tt.args, " "), code, tt.code)
		}
	}
	// A command the tool does not know goes to the app, with its arguments.
	if code, _, errOut := cluvarc(t, "nope", "now"); code != 2 || !strings.Contains(errOut, `unknown command "nope now"; run "app help"`) {
		t.Errorf("cluvarc nope now = %d %q, want the app's usage error", code, errOut)
	}

	// A forwarded command stops when the tool alone is signaled, as a supervisor's SIGTERM does.
	addr := freeAddr(t)
	t.Setenv("HTTP_ADDR", addr)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- forward("serve")(ctx, nil, io.Discard, io.Discard) }()
	waitHealth(t, addr, nil)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("forwarded serve after the tool was signaled = %v, want a clean stop", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("forwarded serve kept running after the tool was signaled")
	}

	if err := os.MkdirAll("public", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("public/index.html", []byte("<h1>shop</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := cluvarc(t, "build", "--out", "."); code != 2 || !strings.Contains(errOut, "in place of public/") {
		t.Errorf("build --out . = %d %q, want 2 and the reason", code, errOut)
	}
	if _, err := os.Stat("public/index.html"); err != nil {
		t.Fatalf("build --out . damaged public/: %v", err)
	}
	must(t, "build")
	if _, err := os.Stat("release/public/index.html"); err != nil {
		t.Errorf("build did not copy public/: %v", err)
	}
	serveRelease(t, filepath.Join("release", "app"+exe(runtime.GOOS)))
}

func TestFlagHelp(t *testing.T) {
	for _, args := range [][]string{{"new", "--help"}, {"build", "-h"}} {
		code, out, errOut := cluvarc(t, args...)
		if code != 0 || !strings.HasPrefix(out, "usage: cluvarc "+args[0]+" ") || errOut != "" {
			t.Errorf("cluvarc %s = %d %q %q, want the usage on stdout and 0", strings.Join(args, " "), code, out, errOut)
		}
	}
}

func TestUnknownCommandWithoutAnApp(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"nope"}, {"nope", "--app", "cmd/app"}, {"nope", "--app"}} {
		if code, _, errOut := cluvarc(t, args...); code != 2 || !strings.HasPrefix(errOut, `cluvarc: unknown command "nope`) {
			t.Errorf("cluvarc %q without an app = %d %q, want the tool's own usage error", args, code, errOut)
		}
	}
}

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// waitHealth waits until the app at addr answers its health route, and checks the answer.
func waitHealth(t *testing.T, addr string, logs *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/health")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || strings.TrimSpace(string(b)) != `{"status":"ok"}` {
				t.Errorf("GET /health = %d %q", resp.StatusCode, b)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the app did not serve: %v\n%s", err, logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// serveRelease runs the built binary as a server would and checks the health route.
func serveRelease(t *testing.T, bin string) {
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "serve")
	cmd.Env = append(os.Environ(), "HTTP_ADDR="+addr)
	var logs bytes.Buffer
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitHealth(t, addr, &logs)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("release binary did not stop cleanly: %v\n%s", err, logs.String())
	}
}
