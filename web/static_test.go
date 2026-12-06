package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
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

func TestStaticRegistrationErrors(t *testing.T) {
	r, _ := newRouter()
	r.Static("/assets/", fstest.MapFS{})
	r.Static("/files", nil)
	if _, err := r.Handler(); err == nil {
		t.Fatal("Handler should reject a bad prefix and a nil file system")
	}
}
