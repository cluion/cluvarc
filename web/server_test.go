package web_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/web"
)

func newServer(t *testing.T, addr string, h http.Handler) *web.Server {
	t.Helper()
	return web.NewServer(addr, h, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestServerDrainsInFlightRequestsOnShutdown(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	r, _ := newRouter()
	r.Get("/slow", func(w http.ResponseWriter, r *http.Request) error {
		close(entered)
		<-release
		_, err := w.Write([]byte("done"))
		return err
	})
	srv := newServer(t, "127.0.0.1:0", mustHandler(t, r))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- srv.Run(ctx) }()

	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := http.Get("http://" + srv.Addr().String() + "/slow")
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		got <- result{body: string(b), err: err}
	}()

	<-entered
	cancel()
	select {
	case err := <-runDone:
		t.Fatalf("Run returned %v before the in-flight request finished", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if res := <-got; res.err != nil || res.body != "done" {
		t.Fatalf("in-flight request = %q, %v; want done", res.body, res.err)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := srv.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestServerStartFailsWhenAddressIsInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := newServer(t, ln.Addr().String(), http.NotFoundHandler())
	if err := srv.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "web: listen") {
		t.Fatalf("Start error = %v, want a listen error", err)
	}
}

func TestServerStopReleasesListenerThatNeverServed(t *testing.T) {
	srv := newServer(t, "127.0.0.1:0", http.NotFoundHandler())
	if srv.Addr() != nil {
		t.Fatal("Addr should be nil before Start")
	}
	if err := srv.Run(context.Background()); err == nil {
		t.Fatal("Run before Start should fail")
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	addr := srv.Addr().String()
	if err := srv.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("address should be free after Stop: %v", err)
	}
	ln.Close()
}
