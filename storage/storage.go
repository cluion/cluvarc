// Package storage defines the file storage contract and a local disk confined to one directory.
package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Disk stores files by slash-separated relative path.
// Open, Exists and Delete report a missing file with an error matching fs.ErrNotExist, except that Exists returns false.
type Disk interface {
	Put(ctx context.Context, path string, r io.Reader) error
	Open(ctx context.Context, path string) (File, error)
	Exists(ctx context.Context, path string) (bool, error)
	Delete(ctx context.Context, path string) error
}

// File is a stored file open for reading.
// Stat reports its size and modification time, and with Seek http.ServeContent can send it, answering range and conditional requests.
// A file that users uploaded goes as an attachment, which browsers download instead of showing, so an uploaded HTML or SVG file cannot run scripts on the site:
//
//	f, err := disk.Open(ctx, p)
//	if errors.Is(err, fs.ErrNotExist) {
//		return web.NewError(http.StatusNotFound, "file not found")
//	}
//	if err != nil {
//		return err
//	}
//	defer f.Close()
//	info, err := f.Stat()
//	if err != nil {
//		return err
//	}
//	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
//	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
//
// To show such a file in the browser, such as an image, send Content-Security-Policy: sandbox in place of Content-Disposition.
//
// http.ServeContent writes the response itself.
// It answers a range it cannot satisfy with 416 in plain text and a failed precondition, such as If-Match, with an empty 412, neither through web.RenderErrors.
// It ignores read and write errors, so a download cut short by a failing disk or by the server's write timeout ends early and nothing is logged.
// Give web.WriteTimeout enough time for the largest file at the slowest client's speed.
type File interface {
	io.ReadSeekCloser
	Stat() (fs.FileInfo, error)
}

// Local is a Disk in a local directory; os.Root keeps every operation inside it, even through symbolic links.
// It refuses an invalid path with an error matching fs.ErrInvalid, so a handler can answer it with 400.
// Put writes to a hidden .tmp- file next to the path and renames it, so a process killed during Put leaves that file behind.
// Remove such files that have not changed for longer than an upload can stall, such as with find <dir> -name '.tmp-*' -mmin +60 -delete.
// Delete removes the file only; directories it leaves empty stay.
type Local struct {
	dir string
}

// Directories and files are created without access for other users, as stored files are often private.
// The group may read them, so a web server in the app's group can serve them.
const (
	dirMode  = 0o750
	fileMode = 0o640
)

// NewLocal returns a disk rooted at dir, creating the directory if it does not exist.
func NewLocal(dir string) (*Local, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	if err := os.MkdirAll(abs, dirMode); err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return &Local{dir: abs}, nil
}

// checkPath accepts relative slash-separated paths without .., NUL bytes, empty parts, parts longer than 255 bytes or parts that start with a dot.
// NUL bytes and long parts would fail only at the final rename, after the whole body was written.
// Dot parts are refused so files such as .env cannot be written and Put's temporary files stay private.
func checkPath(p string) error {
	if !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("storage: invalid path %q: %w", p, fs.ErrInvalid)
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("storage: invalid path %q: parts must not start with a dot: %w", p, fs.ErrInvalid)
		}
		if len(part) > 255 {
			return fmt.Errorf("storage: invalid path %q: parts must be at most 255 bytes: %w", p, fs.ErrInvalid)
		}
	}
	return nil
}

// open validates p and opens the root; the caller closes it.
func (l *Local) open(ctx context.Context, p string) (*os.Root, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkPath(p); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return nil, fmt.Errorf("storage: %w", err)
	}
	return root, nil
}

// Put writes r to p, creating parent directories; readers never see a partly written file.
// Once ctx is done, it stops reading r and returns ctx's error.
func (l *Local) Put(ctx context.Context, p string, r io.Reader) error {
	root, err := l.open(ctx, p)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Dir(p)
	if err := root.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("storage: put %s: %w", p, err)
	}
	tmp := path.Join(dir, ".tmp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return fmt.Errorf("storage: put %s: %w", p, err)
	}
	_, err = io.Copy(f, ctxReader{ctx, r})
	if err == nil {
		// Flush the data before the rename, so a crash cannot leave an empty file under the final name.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, p)
	}
	if err != nil {
		// The temporary file is useless now; a failed removal leaves only a hidden file behind.
		_ = root.Remove(tmp)
		return fmt.Errorf("storage: put %s: %w", p, err)
	}
	return nil
}

// ctxReader fails its reads once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Open opens the file at p for reading.
func (l *Local) Open(ctx context.Context, p string) (File, error) {
	root, err := l.open(ctx, p)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(p)
	if err != nil {
		return nil, fmt.Errorf("storage: open %s: %w", p, err)
	}
	info, err := f.Stat()
	if err == nil && info.IsDir() {
		err = errors.New("is a directory")
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("storage: open %s: %w", p, err)
	}
	return f, nil
}

// Exists reports whether p is a file.
func (l *Local) Exists(ctx context.Context, p string) (bool, error) {
	root, err := l.open(ctx, p)
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("storage: stat %s: %w", p, err)
	}
	return !info.IsDir(), nil
}

// Delete removes the file at p; directories are not removed.
func (l *Local) Delete(ctx context.Context, p string) error {
	root, err := l.open(ctx, p)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(p)
	if err == nil && info.IsDir() {
		err = errors.New("is a directory")
	}
	if err == nil {
		err = root.Remove(p)
	}
	if err != nil {
		return fmt.Errorf("storage: delete %s: %w", p, err)
	}
	return nil
}
