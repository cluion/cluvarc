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

	"go.cluion.com/cluvarc/examples/api/bootstrap"
)

// TestAPI runs the whole app on a real port, then cancels it and expects a clean shutdown.
func TestAPI(t *testing.T) {
	cfg := bootstrap.DefaultConfig()
	cfg.HTTPAddr = "127.0.0.1:0"
	a, server, err := bootstrap.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	base := "http://" + waitAddr(t, server.Addr)

	tests := []struct {
		method, path, body string
		wantStatus         int
		wantBody           string
	}{
		{"GET", "/health", "", 200, `{"status":"ok"}`},
		{"POST", "/users", `{"name":"Ada","email":"ada@example.com"}`, 201, `{"id":1,"name":"Ada","email":"ada@example.com"}`},
		{"GET", "/users/1", "", 200, `{"id":1,"name":"Ada","email":"ada@example.com"}`},
		{"GET", "/users/2", "", 404, `"detail":"user not found"`},
		{"GET", "/users/abc", "", 400, `"detail":"invalid path parameter \"id\""`},
		{"POST", "/users", `{"name":"","email":"x"}`, 422, `"errors":[{"field":"name","message":"is required"},{"field":"email","message":"must be a valid email address"}]`},
		{"POST", "/orders", `{"user_id":1}`, 201, `{"id":1,"user_id":1}`},
		{"POST", "/orders", `{"user_id":9}`, 422, `{"field":"user_id","message":"does not exist"}`},
		{"DELETE", "/users/1", "", 405, `"title":"Method Not Allowed"`},
	}
	for _, tt := range tests {
		status, body := call(t, tt.method, base+tt.path, tt.body)
		if status != tt.wantStatus || !strings.Contains(body, tt.wantBody) {
			t.Errorf("%s %s = %d %s, want %d containing %s", tt.method, tt.path, status, body, tt.wantStatus, tt.wantBody)
		}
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
