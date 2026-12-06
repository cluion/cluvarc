package web

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Static serves the files in fsys under prefix for GET and HEAD, with range and conditional request support.
// A directory serves its index.html; a request for one without the final slash is redirected to add it, so links relative to the page work.
// Directories are never listed, and paths with an element starting with a dot, such as .env, are never served.
func (r *Router) Static(prefix string, fsys fs.FS) {
	if fsys == nil {
		r.fail(fmt.Errorf("web: static %q: nil file system", r.prefix+prefix))
		return
	}
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/")) {
		r.fail(fmt.Errorf("web: static prefix %q must start with / and must not end with /", prefix))
		return
	}
	r.Get(prefix+"/{path...}", func(w http.ResponseWriter, req *http.Request) error {
		return serveFile(w, req, fsys, req.PathValue("path"))
	})
}

var errFileNotFound = NewError(http.StatusNotFound, "file not found")

func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) error {
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	if !fs.ValidPath(name) || name == "." || hidden(name) {
		return errFileNotFound
	}
	f, err := fsys.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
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
	http.ServeContent(w, r, info.Name(), info.ModTime(), content)
	return nil
}

func hidden(name string) bool {
	for elem := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(elem, ".") {
			return true
		}
	}
	return false
}
