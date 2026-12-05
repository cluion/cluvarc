package bootstrap_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/database"
	"go.cluion.com/cluvarc/examples/api/bootstrap"
	"go.cluion.com/cluvarc/internal/dbtest"
	"go.cluion.com/cluvarc/logging"
)

// newApp wires the app on an empty PostgreSQL schema and a temporary storage directory, logging to log.
// The test is skipped when PostgreSQL is not configured.
func newApp(t *testing.T, log io.Writer) (*bootstrap.App, *database.DB, string) {
	t.Helper()
	db := dbtest.Open(t, database.Postgres)
	cfg := bootstrap.DefaultConfig()
	cfg.HTTPAddr = "127.0.0.1:0"
	cfg.StorageDir = t.TempDir()
	a, err := bootstrap.New(cfg, db, logging.New(log, logging.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	return a, db, cfg.StorageDir
}

// TestAPI migrates, runs the whole app on a real port, waits for the background jobs, then cancels it and expects a clean shutdown.
func TestAPI(t *testing.T) {
	var logs lockedBuffer
	a, db, dir := newApp(t, &logs)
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

	// Each new user queued a welcome job; Ada's finds nothing to do if it runs after her deletion.
	waitFor(t, "the queued jobs to finish", func() bool {
		var n int
		return db.QueryRow("SELECT COUNT(*) FROM cluvarc_jobs").Scan(&n) == nil && n == 0
	})
	b, err := os.ReadFile(filepath.Join(dir, "outbox", "welcome-2.txt"))
	if want := "To: grace@example.com\n\nWelcome, Grace!\n"; err != nil || string(b) != want {
		t.Errorf("welcome message = %q, %v; want %q", b, err, want)
	}
	if logs.count("user created") != 2 || logs.count("user_id=2") == 0 {
		t.Errorf("log =\n%s\nwant a user created entry for each new user", logs.String())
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
	a, _, _ := newApp(t, io.Discard)
	ctx := t.Context()
	for range 2 {
		done, err := a.Migrator.Up(ctx)
		if err != nil || len(done) != 3 {
			t.Fatalf("Up = %v, %v; want all three modules applied", done, err)
		}
		for _, module := range []cluvarc.ModuleID{"order", "user", "framework.queue"} {
			if _, err := a.Migrator.Rollback(ctx, module, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// waitAddr waits until the server has started listening, since Run starts it in the background.
func waitAddr(t *testing.T, addr func() net.Addr) string {
	t.Helper()
	waitFor(t, "the server to listen", func() bool { return addr() != nil })
	return addr().String()
}

// waitFor polls cond for up to 5 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockedBuffer collects log output written by concurrent requests and jobs.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) count(s string) int { return strings.Count(b.String(), s) }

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
