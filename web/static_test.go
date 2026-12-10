package web_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cluion/cluvarc/web"
)

func TestStaticServesFilesSafely(t *testing.T) {
	fsys := fstest.MapFS{
		"app.css":      {Data: []byte("body{}")},
		"img/logo.svg": {Data: []byte("<svg/>")},
		".env":         {Data: []byte("SECRET=1")},
		"img/.hidden":  {Data: []byte("x")},
	}
	r, _ := newRouter()
	r.Static("/assets", fsys)
	h := mustHandler(t, r)

	rec := request(h, http.MethodGet, "/assets/app.css", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "body{}" || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("GET app.css: status = %d, Content-Type = %q, body = %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if rec := request(h, http.MethodHead, "/assets/img/logo.svg", ""); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD logo.svg: status = %d, body = %q", rec.Code, rec.Body)
	}

	req := httptest.NewRequest(http.MethodGet, "/assets/app.css", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "body" {
		t.Fatalf("range: status = %d, body = %q", rec.Code, rec.Body)
	}

	for _, target := range []string{"/assets/missing.js", "/assets/img/", "/assets/.env", "/assets/img/.hidden"} {
		rec := request(h, http.MethodGet, target, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", target, rec.Code)
		}
		decodeProblem(t, rec)
	}
}

func TestStaticServesDirectoryIndex(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":      {Data: []byte("home")},
		"docs/index.html": {Data: []byte("docs")},
	}
	r, _ := newRouter()
	r.Static("", fsys)
	h := mustHandler(t, r)

	for target, want := range map[string]string{"/": "home", "/docs/": "docs"} {
		rec := request(h, http.MethodGet, target, "")
		if rec.Code != http.StatusOK || rec.Body.String() != want || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("GET %s: status = %d, Content-Type = %q, body = %q", target, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	rec := request(h, http.MethodGet, "/docs?lang=en", "")
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/docs/?lang=en" {
		t.Fatalf("GET /docs: status = %d, Location = %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestStaticFallbackAndCacheControl(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"index.html": "page", "favicon.ico": "icon", "assets/app.js": "script"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const immutable = "public, max-age=31536000, immutable"
	r, _ := newRouter()
	r.Static("/app/assets", os.DirFS(filepath.Join(dir, "assets")), web.CacheControl(immutable))
	r.Static("/app", os.DirFS(dir), web.Fallback("index.html"), web.CacheControl("no-cache"))
	h := mustHandler(t, r)

	for _, tt := range []struct {
		target, body, cache string
		status              int
	}{
		{"/app/", "page", "no-cache", 200},
		{"/app/events/5", "page", "no-cache", 200},
		{"/app/events/", "page", "no-cache", 200},
		{"/app/index.html/x", "page", "no-cache", 200},
		{"/app/favicon.ico", "icon", "no-cache", 200},
		{"/app/assets/app.js", "script", immutable, 200},
		// A missing asset, a path with a dot and a hidden path are not answered with the page.
		{"/app/assets/missing.js", "", "", 404},
		{"/app/assets/chunk", "", "", 404},
		{"/app/assets/app.js/x", "", "", 404},
		{"/app/missing.png", "", "", 404},
		{"/app/.git/config", "", "", 404},
	} {
		rec := request(h, http.MethodGet, tt.target, "")
		if rec.Code != tt.status || rec.Header().Get("Cache-Control") != tt.cache || (tt.status == 200 && rec.Body.String() != tt.body) {
			t.Errorf("GET %s: status = %d, Cache-Control = %q, body = %q; want %d, %q, %q", tt.target, rec.Code, rec.Header().Get("Cache-Control"), rec.Body, tt.status, tt.cache, tt.body)
		}
	}
	if rec := request(h, http.MethodGet, "/app/events/5", ""); !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("fallback Content-Type = %q, want text/html", rec.Header().Get("Content-Type"))
	}
}

// Files that do not exist yet, such as a frontend still being built, get a warning instead of an error.
func TestStaticWarnsOfMissingFiles(t *testing.T) {
	for name, tt := range map[string]struct {
		fsys fs.FS
		opts []web.StaticOption
		want string
	}{
		"directory": {os.DirFS(filepath.Join(t.TempDir(), "dist")), nil, "static files not found"},
		"fallback":  {fstest.MapFS{"app.js": {}}, []web.StaticOption{web.Fallback("index.html")}, "static fallback file not found"},
		"present":   {fstest.MapFS{"index.html": {}}, []web.StaticOption{web.Fallback("index.html")}, ""},
	} {
		r, logs := newRouter()
		r.Static("/app", tt.fsys, tt.opts...)
		mustHandler(t, r)
		if got := logs.String(); tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
			t.Errorf("%s: log = %q, want %q", name, got, tt.want)
		}
	}
}

// The app did not write the pattern that Static registers, so a conflict names the Static call.
func TestStaticConflictsNameStatic(t *testing.T) {
	for name, register := range map[string]func(r *web.Router){
		"route first":  func(r *web.Router) { r.Get("/app/{rest...}", text("x")); r.Static("/app", fstest.MapFS{}) },
		"static first": func(r *web.Router) { r.Static("/app", fstest.MapFS{}); r.Get("/app/{rest...}", text("x")) },
		"static twice": func(r *web.Router) { r.Static("/app", fstest.MapFS{}); r.Static("/app", fstest.MapFS{}) },
	} {
		r, _ := newRouter()
		register(r)
		_, err := r.Handler()
		if err == nil || !strings.Contains(err.Error(), `"GET /app/{path...}" (Static "/app")`) || strings.Contains(err.Error(), `(Static "/app") (Static`) {
			t.Errorf("%s: Handler error = %v, want the Static pattern named once", name, err)
		}
	}
}

func TestStaticRegistrationErrors(t *testing.T) {
	for name, register := range map[string]func(r *web.Router){
		"prefix":           func(r *web.Router) { r.Static("/assets/", fstest.MapFS{}) },
		"file system":      func(r *web.Router) { r.Static("/files", nil) },
		"fallback outside": func(r *web.Router) { r.Static("/app", fstest.MapFS{}, web.Fallback("../index.html")) },
		"hidden fallback":  func(r *web.Router) { r.Static("/app", fstest.MapFS{}, web.Fallback(".index.html")) },
		"empty cache":      func(r *web.Router) { r.Static("/app", fstest.MapFS{}, web.CacheControl("")) },
		"newline in cache": func(r *web.Router) { r.Static("/app", fstest.MapFS{}, web.CacheControl("no-cache\r\nX-A: 1")) },
	} {
		r, _ := newRouter()
		register(r)
		if _, err := r.Handler(); err == nil || !strings.Contains(err.Error(), "web: static") {
			t.Errorf("%s: Handler error = %v, want a web: static error", name, err)
		}
	}
}
