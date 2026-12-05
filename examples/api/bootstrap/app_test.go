package bootstrap_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/examples/api/bootstrap"
	"go.cluion.com/cluvarc/internal/dbtest"
)

// newApp wires the app on an empty PostgreSQL schema; the test is skipped when PostgreSQL is not configured.
func newApp(t *testing.T) (*bootstrap.App, *database.DB) {
	t.Helper()
	db := dbtest.Open(t, database.Postgres)
	cfg := bootstrap.DefaultConfig()
	cfg.HTTPAddr = "127.0.0.1:0"
	a, err := bootstrap.New(cfg, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return a, db
}

// TestAPI migrates, runs the whole app on a real port, then cancels it and expects a clean shutdown.
func TestAPI(t *testing.T) {
	a, db := newApp(t)
	if _, err := a.Migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	base := "http://" + waitAddr(t, a.Server.Addr)

	tests := []struct {
		method, path, body string
		wantStatus         int
		wantBody           string
	}{
		{"GET", "/health", "", 200, `{"status":"ok"}`},
		{"POST", "/users", `{"name":"Ada","email":"ada@example.com"}`, 201, `{"id":1,"name":"Ada","email":"ada@example.com"}`},
		{"POST", "/users", `{"name":"Grace","email":"grace@example.com"}`, 201, `{"id":2,"name":"Grace","email":"grace@example.com"}`},
		{"GET", "/users", "", 200, `[{"id":1,"name":"Ada","email":"ada@example.com"},{"id":2,"name":"Grace","email":"grace@example.com"}]`},
		{"GET", "/users?limit=1&offset=1", "", 200, `[{"id":2,"name":"Grace","email":"grace@example.com"}]`},
		{"GET", "/users?limit=500", "", 422, `{"field":"limit","message":"must be at most 100"}`},
		{"GET", "/users/1", "", 200, `{"id":1,"name":"Ada","email":"ada@example.com"}`},
		{"GET", "/users/9", "", 404, `"detail":"user not found"`},
		{"GET", "/users/abc", "", 400, `"detail":"invalid path parameter \"id\""`},
		{"POST", "/users", `{"name":"","email":"x"}`, 422, `"errors":[{"field":"name","message":"is required"},{"field":"email","message":"must be a valid email address"}]`},
		{"PUT", "/users/1", `{"name":"Ada Lovelace","email":"ada@example.com"}`, 200, `{"id":1,"name":"Ada Lovelace","email":"ada@example.com"}`},
		{"GET", "/users/1", "", 200, `"name":"Ada Lovelace"`},
		{"PUT", "/users/9", `{"name":"Nobody","email":"nobody@example.com"}`, 404, `"detail":"user not found"`},
		{"POST", "/orders", `{"user_id":1}`, 201, `{"id":1,"user_id":1}`},
		{"POST", "/orders", `{"user_id":9}`, 422, `{"field":"user_id","message":"does not exist"}`},
		{"DELETE", "/users/1", "", 204, ""},
		{"GET", "/users/1", "", 404, `"detail":"user not found"`},
		{"DELETE", "/users/1", "", 404, `"detail":"user not found"`},
		{"PATCH", "/users/2", "", 405, `"title":"Method Not Allowed"`},
	}
	for _, tt := range tests {
		status, body := call(t, tt.method, base+tt.path, tt.body)
		if status != tt.wantStatus || !strings.Contains(body, tt.wantBody) {
			t.Errorf("%s %s = %d %s, want %d containing %s", tt.method, tt.path, status, body, tt.wantStatus, tt.wantBody)
		}
	}
	// Deleting the user removed their order through the foreign key.
	var orders int
	if err := db.QueryRow("SELECT COUNT(*) FROM orders").Scan(&orders); err != nil || orders != 0 {
		t.Errorf("orders left = %d, %v; want 0", orders, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("app did not shut down")
	}
}

// TestMigrationsAreReproducible rolls every module back in reverse order and migrates again.
func TestMigrationsAreReproducible(t *testing.T) {
	a, _ := newApp(t)
	ctx := t.Context()
	for range 2 {
		done, err := a.Migrator.Up(ctx)
		if err != nil || len(done) != 2 {
			t.Fatalf("Up = %v, %v; want both modules applied", done, err)
		}
		for _, module := range []cluvarc.ModuleID{"order", "user"} {
			if _, err := a.Migrator.Rollback(ctx, module, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// waitAddr waits until the server has started listening, since Run starts it in the background.
func waitAddr(t *testing.T, addr func() net.Addr) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a := addr(); a != nil {
			return a.String()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("server did not start listening")
	return ""
}

func call(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}
