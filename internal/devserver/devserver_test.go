package devserver

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// server is a program that answers every request with its version until interrupted.
const server = `package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
)

func main() {
	srv := &http.Server{Addr: os.Args[1], Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "VERSION")
	})}
	go func() {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		<-ctx.Done()
		stop()
		srv.Shutdown(context.Background())
	}()
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		panic(err)
	}
}
`

func TestRunRebuildsAndRestarts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds Go programs")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module devtest\n\ngo 1.27\n")
	write(t, dir, "main.go", strings.Replace(server, "VERSION", "v1", 1))
	addr := freeAddr(t)
	var log lockedBuffer
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Package: ".", Args: []string{addr}, Interval: 50 * time.Millisecond, Log: &log, Stdout: io.Discard, Stderr: io.Discard})
	}()

	waitBody(t, addr, "v1")
	write(t, dir, "main.go", strings.Replace(server, "VERSION", "v2", 1))
	waitBody(t, addr, "v2")

	write(t, dir, "main.go", "package main\n\nfunc main() { broken }\n")
	waitFor(t, "the build failure to be reported", func() bool { return strings.Contains(log.String(), "build failed") })
	if body := get(addr); body != "v2" {
		t.Fatalf("after a failed build the app answers %q, want the running v2", body)
	}

	write(t, dir, "main.go", strings.Replace(server, "VERSION", "v3", 1))
	waitBody(t, addr, "v3")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if body := get(addr); body != "" {
		t.Fatalf("the app still answers %q after Run returned", body)
	}
	if strings.Contains(log.String(), "app exited") {
		t.Errorf("log reports the tool's own restarts as exits:\n%s", log.String())
	}
}

func TestEnvChangeSurvivesAFailedBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds Go programs")
	}
	dir := t.TempDir()
	v1 := strings.Replace(server, "VERSION", "v1", 1)
	write(t, dir, "go.mod", "module devtest\n\ngo 1.27\n")
	write(t, dir, "main.go", v1)
	addr := freeAddr(t)
	var log lockedBuffer
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Package: ".", Args: []string{addr}, Interval: 50 * time.Millisecond, Log: &log, Stdout: io.Discard, Stderr: io.Discard})
	}()
	waitBody(t, addr, "v1")

	// .env changes together with a broken build; fixing the code back to the running binary must still restart the app.
	write(t, dir, ".env", "A=1\n")
	write(t, dir, "main.go", "package main\n\nfunc main() { broken }\n")
	waitFor(t, "the build failure to be reported", func() bool { return strings.Contains(log.String(), "build failed") })
	write(t, dir, "main.go", v1)
	waitFor(t, "the app to restart for .env", func() bool { return strings.Count(log.String(), "started in") == 2 })

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestRebuildRestartsOnlyWhenNeeded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds Go programs")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module devtest\n\ngo 1.27\n")
	write(t, dir, "main.go", strings.Replace(server, "VERSION", "v1", 1))
	addr := freeAddr(t)
	var log lockedBuffer
	d := &dev{o: Options{Dir: dir, Package: ".", Args: []string{addr}, Log: &log, Stdout: io.Discard, Stderr: io.Discard}, bin: filepath.Join(t.TempDir(), "app"+exe())}
	defer d.stop()
	files, err := snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.rebuild(t.Context(), files, true)
	waitBody(t, addr, "v1")
	first := d.proc

	// A change that leaves the binary as it was, such as to a frontend file, does not restart the app.
	write(t, dir, "notes.txt", "x")
	files, _ = snapshot(dir)
	d.rebuild(t.Context(), files, false)
	if d.proc != first {
		t.Fatal("an identical binary restarted the app")
	}
	// A .env change restarts it, since configuration is read at startup.
	d.rebuild(t.Context(), files, true)
	if d.proc == first {
		t.Fatal("a forced rebuild did not restart the app")
	}
	waitBody(t, addr, "v1")

	// A failure is printed once however often it repeats, and its fix is reported even when the app stays as it was.
	running := d.proc
	write(t, dir, "main.go", "package main\n\nfunc main() {")
	files, _ = snapshot(dir)
	d.rebuild(t.Context(), files, false)
	d.rebuild(t.Context(), files, false)
	if n := strings.Count(log.String(), "build failed"); n != 1 {
		t.Fatalf("build failure printed %d times, want once", n)
	}
	write(t, dir, "main.go", strings.Replace(server, "VERSION", "v1", 1))
	files, _ = snapshot(dir)
	d.rebuild(t.Context(), files, false)
	if d.proc != running || !strings.Contains(log.String(), "build fixed") {
		t.Fatalf("after the fix: restarted = %v, log %q; want the same app and a note", d.proc != running, log.String())
	}
}

func TestSnapshotSkipsTestsAndToolDirectories(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"main.go", "main_test.go", ".env", "modules/app/migrations/1_a.up.sql", ".git/HEAD", "node_modules/x/index.js", "web/node_modules/y/index.js", "storage/app.db", "modules/storage/module.go", "web/src/App.vue", "logs/dev.log", "volume/data"} {
		write(t, dir, name, "x")
	}
	want := []string{".env", "main.go", "modules/app/migrations/1_a.up.sql", "modules/storage/module.go", "web/src/App.vue"}
	// An unreadable directory, such as a database volume owned by another user, is skipped.
	volume := filepath.Join(dir, "volume")
	if err := os.Chmod(volume, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(volume, 0o755) })
	// Root, as in a CI container, and Windows read it anyway, so there it is listed like any other directory.
	if _, err := os.ReadDir(volume); err == nil {
		want = append(want, "volume/data")
		slices.Sort(want)
	}
	files, err := snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for name := range files {
		got = append(got, name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("snapshot = %v, want %v", got, want)
	}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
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

// get returns the response body, or "" when the app does not answer.
func get(addr string) string {
	c := http.Client{Timeout: time.Second}
	resp, err := c.Get("http://" + addr)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func waitBody(t *testing.T, addr, want string) {
	t.Helper()
	waitFor(t, "the app to answer "+want, func() bool { return get(addr) == want })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lockedBuffer collects the tool's messages, which the app's exit watcher may write concurrently.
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
