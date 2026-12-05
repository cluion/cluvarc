package storage_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.cluion.com/cluvarc/storage"
)

var _ storage.Disk = (*storage.Local)(nil)

func newDisk(t *testing.T) (*storage.Local, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "app")
	disk, err := storage.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	return disk, dir
}

func read(t *testing.T, disk *storage.Local, p string) string {
	t.Helper()
	rc, err := disk.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPutOpenDelete(t *testing.T) {
	ctx := context.Background()
	disk, dir := newDisk(t)
	if err := disk.Put(ctx, "outbox/2026/welcome.txt", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, disk, "outbox/2026/welcome.txt"); got != "hello" {
		t.Fatalf("content = %q", got)
	}
	if err := disk.Put(ctx, "outbox/2026/welcome.txt", strings.NewReader("again")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, disk, "outbox/2026/welcome.txt"); got != "again" {
		t.Fatalf("overwritten content = %q", got)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "outbox/2026"))
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, want no temporary files left", len(entries))
	}
	if ok, err := disk.Exists(ctx, "outbox/2026/welcome.txt"); err != nil || !ok {
		t.Fatalf("Exists = %v, %v", ok, err)
	}
	if ok, err := disk.Exists(ctx, "outbox/2026"); err != nil || ok {
		t.Fatalf("Exists(directory) = %v, %v; want false", ok, err)
	}
	if err := disk.Delete(ctx, "outbox/2026/welcome.txt"); err != nil {
		t.Fatal(err)
	}
	if ok, err := disk.Exists(ctx, "outbox/2026/welcome.txt"); err != nil || ok {
		t.Fatalf("Exists after delete = %v, %v", ok, err)
	}
	if _, err := disk.Open(ctx, "outbox/2026/welcome.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open missing = %v, want fs.ErrNotExist", err)
	}
	if err := disk.Delete(ctx, "outbox/2026/welcome.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Delete missing = %v, want fs.ErrNotExist", err)
	}
	if _, err := disk.Open(ctx, "outbox"); err == nil {
		t.Fatal("Open should refuse a directory")
	}
	if err := disk.Delete(ctx, "outbox"); err == nil {
		t.Fatal("Delete should refuse a directory")
	}
}

func TestRejectsUnsafePaths(t *testing.T) {
	ctx := context.Background()
	disk, dir := newDisk(t)
	outside := filepath.Join(filepath.Dir(dir), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../secret.txt", "a/../../secret.txt", "/etc/passwd", "", ".", "a//b", ".env", "a/.git/config", `a\b`} {
		if err := disk.Put(ctx, p, strings.NewReader("x")); err == nil {
			t.Errorf("Put(%q) should be refused", p)
		}
		if _, err := disk.Open(ctx, p); err == nil {
			t.Errorf("Open(%q) should be refused", p)
		}
	}
	// A symbolic link inside the root must not lead outside it.
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := disk.Open(ctx, "link.txt"); err == nil {
		t.Fatal("Open followed a symbolic link out of the root")
	}
	if err := os.Symlink(filepath.Dir(dir), filepath.Join(dir, "up")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, "up/secret.txt", strings.NewReader("overwritten")); err == nil {
		t.Fatal("Put followed a symbolic link out of the root")
	}
	if b, _ := os.ReadFile(outside); string(b) != "secret" {
		t.Fatalf("file outside the root changed to %q", b)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestPutFailureLeavesNothing(t *testing.T) {
	disk, dir := newDisk(t)
	if err := disk.Put(context.Background(), "a/b.txt", failingReader{}); err == nil {
		t.Fatal("Put should report the read error")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "a"))
	if len(entries) != 0 {
		t.Fatalf("a failed Put left %d entries", len(entries))
	}
}

func TestCanceledContext(t *testing.T) {
	disk, _ := newDisk(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := disk.Put(ctx, "a.txt", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put = %v, want context.Canceled", err)
	}
}
