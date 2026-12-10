package storage_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/storage"
)

var _ storage.Disk = (*storage.Local)(nil)

func newDisk(t testing.TB) (*storage.Local, string) {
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

func TestOpenedFilesServeDownloads(t *testing.T) {
	disk, _ := newDisk(t)
	if err := disk.Put(context.Background(), "docs/report.pdf", strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := disk.Open(r.Context(), "docs/report.pdf")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.Size() != 10 || info.Name() != "report.pdf" {
			t.Fatalf("Stat = %v, %v; want report.pdf of 10 bytes", info, err)
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	})
	send := func(header, value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/download", nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := send("", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "0123456789" || rec.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("GET: status = %d, Content-Type = %q, body = %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec := send("Range", "bytes=2-5"); rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("range: status = %d, body = %q; want 206 2345", rec.Code, rec.Body)
	}
	if rec := send("If-Modified-Since", rec.Header().Get("Last-Modified")); rec.Code != http.StatusNotModified {
		t.Fatalf("conditional: status = %d, want 304", rec.Code)
	}
}

func TestOtherUsersCannotReadFiles(t *testing.T) {
	disk, dir := newDisk(t)
	if err := disk.Put(context.Background(), "a/b.txt", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "a", "a/b.txt"} {
		info, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&0o007 != 0 {
			t.Errorf("%q has mode %v; want no access for other users", p, perm)
		}
	}
}

func TestRejectsUnsafePaths(t *testing.T) {
	ctx := context.Background()
	disk, dir := newDisk(t)
	outside := filepath.Join(filepath.Dir(dir), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../secret.txt", "a/../../secret.txt", "/etc/passwd", "", ".", "a//b", ".env", "a/.git/config", `a\b`, "a\x00b", strings.Repeat("a", 256)} {
		if err := disk.Put(ctx, p, strings.NewReader("x")); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Put(%q) = %v, want fs.ErrInvalid", p, err)
		}
		if _, err := disk.Open(ctx, p); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Open(%q) = %v, want fs.ErrInvalid", p, err)
		}
	}
	// Names the file system would refuse only at the final rename are refused before the body is read.
	for _, p := range []string{"a\x00b", strings.Repeat("a", 256)} {
		if err := disk.Put(ctx, p, failingReader{}); err == nil || strings.Contains(err.Error(), "read failed") {
			t.Errorf("Put(%q) = %v; want it refused before reading the body", p, err)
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

// cancelReader cancels a context when read, as a client that goes away mid-upload.
type cancelReader struct{ cancel context.CancelFunc }

func (r cancelReader) Read([]byte) (int, error) {
	r.cancel()
	return 0, io.EOF
}

func TestPutStopsWhenCanceled(t *testing.T) {
	disk, dir := newDisk(t)
	ctx, cancel := context.WithCancel(context.Background())
	body := io.MultiReader(strings.NewReader("a"), cancelReader{cancel}, strings.NewReader("b"), strings.NewReader("c"))
	if err := disk.Put(ctx, "a/b.txt", body); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put = %v, want context.Canceled", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "a")); len(entries) != 0 {
		t.Fatalf("a canceled Put left %d entries", len(entries))
	}
}

// FuzzPutStaysInside checks that a stored file is always inside the disk's directory and never hidden.
func FuzzPutStaysInside(f *testing.F) {
	for _, p := range []string{"a.txt", "a/b/c.txt", "../x", "a/../../x", "/etc/x", `a\..\x`, ".env", "a/.tmp-1", "a//b", "a/./b", "\x00"} {
		f.Add(p)
	}
	disk, dir := newDisk(f)
	f.Fuzz(func(t *testing.T, p string) {
		if err := disk.Put(context.Background(), p, strings.NewReader("x")); err != nil {
			return
		}
		rel, err := filepath.Rel(dir, filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil || !filepath.IsLocal(rel) {
			t.Fatalf("Put(%q) wrote outside the disk", p)
		}
		for part := range strings.SplitSeq(p, "/") {
			if strings.HasPrefix(part, ".") {
				t.Fatalf("Put(%q) wrote a hidden path", p)
			}
		}
		if got := read(t, disk, p); got != "x" {
			t.Fatalf("Open(%q) = %q, want x", p, got)
		}
	})
}
