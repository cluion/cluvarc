package web_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cluion/cluvarc/web"
)

// FuzzTypedInput checks that no client input makes a typed handler panic or answer with a server error.
func FuzzTypedInput(f *testing.F) {
	f.Add("7", "notify=true", "r-1", "application/json", []byte(`{"name":"Ada","email":"ada@example.com"}`))
	f.Add("x", "notify=maybe", "", "application/json", []byte(`{"name":1}`))
	f.Add("9223372036854775808", "notify=1&notify=0", "\x00", "text/plain", []byte(`{`))
	f.Add("-1", "%zz", "a\r\nb", "application/json; charset=latin1", []byte(`{"name":"A","name":"B","extra":[]}`))
	h := typedRouter(f, func(r *web.Router) { web.Put(r, "/users/{id}", echo[updateUser]) })
	f.Fuzz(func(t *testing.T, id, query, header, contentType string, body []byte) {
		req := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(body))
		req.URL.Path = "/users/" + id
		req.URL.RawPath = "/users/" + url.PathEscape(id)
		req.URL.RawQuery = query
		req.Header.Set("X-Request-ID", header)
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code >= 500 {
			t.Fatalf("status %d for id %q, query %q, header %q, type %q, body %q: %s", rec.Code, id, query, header, contentType, body, rec.Body)
		}
	})
}
