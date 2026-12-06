package web

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"syscall"
)

// Static serves the files in fsys under prefix for GET and HEAD, with range and conditional request support.
// A directory serves its index.html; a request for one without the final slash is redirected to add it, so links relative to the page work.
// Directories are never listed, and paths with an element starting with a dot, such as .env, are never served.
// A longer prefix takes its paths from a shorter one, so assets and the page around them can be served with different options.
// A missing fsys root or Fallback file only gets a warning in the log, since a frontend may still be building; its paths get 404 until it exists.
// http.ServeContent sends the files, so a range it cannot satisfy gets 416 in plain text and a failed precondition, such as If-Match, an empty 412, neither through RenderErrors.
func (r *Router) Static(prefix string, fsys fs.FS, opts ...StaticOption) {
	if fsys == nil {
		r.fail(fmt.Errorf("web: static %q: nil file system", r.prefix+prefix))
		return
	}
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/")) {
		r.fail(fmt.Errorf("web: static prefix %q must start with / and must not end with /", prefix))
		return
	}
	var s static
	for _, opt := range opts {
		if err := opt(&s); err != nil {
			r.fail(fmt.Errorf("web: static %q: %w", r.prefix+prefix, err))
			return
		}
	}
	if _, err := fs.Stat(fsys, "."); err != nil {
		r.table.log.Warn("web: static files not found; their paths get 404 until they exist", "prefix", r.prefix+prefix, "error", err)
	} else if s.fallback != "" {
		if _, err := fs.Stat(fsys, s.fallback); err != nil {
			r.table.log.Warn("web: static fallback file not found; paths without a file get 404 until it exists", "prefix", r.prefix+prefix, "error", err)
		}
	}
	n := len(r.table.routes)
	r.Get(prefix+"/{path...}", func(w http.ResponseWriter, req *http.Request) error {
		return s.serve(w, req, fsys, req.PathValue("path"))
	})
	if len(r.table.routes) > n {
		r.table.routes[n].static = r.prefix + prefix
	}
}

// StaticOption configures Static.
type StaticOption func(*static) error

type static struct {
	fallback, cacheControl string
}

// Fallback answers a request for a missing file with the file name in fsys, such as index.html for an app that routes on the client, so reloading one of its pages works.
// A path whose last element has a dot, such as /assets/app.js, still gets 404, so a missing script or image is not answered with the page.
func Fallback(name string) StaticOption {
	return func(s *static) error {
		if !fs.ValidPath(name) || name == "." || hidden(name) {
			return fmt.Errorf("invalid fallback file %q", name)
		}
		s.fallback = name
		return nil
	}
}

// CacheControl sets the Cache-Control header of the files Static serves.
// Use "no-cache" for pages, which browsers then check for a new release, and "public, max-age=31536000, immutable" for assets whose names change with their content.
func CacheControl(value string) StaticOption {
	return func(s *static) error {
		if value == "" || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("invalid Cache-Control %q", value)
		}
		s.cacheControl = value
		return nil
	}
}

var errFileNotFound = NewError(http.StatusNotFound, "file not found")

func (s *static) serve(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) error {
	// The request's last element decides, so /events/ falls back although its index.html has a dot.
	fallback := s.fallback != "" && !strings.Contains(path.Base("/"+name), ".")
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	if !fs.ValidPath(name) || name == "." || hidden(name) {
		return errFileNotFound
	}
	f, err := fsys.Open(name)
	if missing(err) && fallback {
		name = s.fallback
		f, err = fsys.Open(name)
	}
	if missing(err) {
		return errFileNotFound
	}
	if err != nil {
		return fmt.Errorf("web: open static file %q: %w", name, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("web: stat static file %q: %w", name, err)
	}
	if info.IsDir() {
		target := path.Base(name) + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return nil
	}
	content, ok := f.(io.ReadSeeker)
	if !ok {
		return fmt.Errorf("web: static file %q does not support seeking", name)
	}
	if s.cacheControl != "" {
		w.Header().Set("Cache-Control", s.cacheControl)
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), content)
	return nil
}

// missing reports whether err means there is no such file; os.DirFS reports a path under a file, such as app.css/x, as ENOTDIR.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func hidden(name string) bool {
	for elem := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(elem, ".") {
			return true
		}
	}
	return false
}
