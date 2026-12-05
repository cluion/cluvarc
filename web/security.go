package web

import (
	"fmt"
	"net/http"
)

// RouterOption configures a Router.
type RouterOption func(*table)

// TrustedOrigins lets browsers on these origins, such as "https://app.example.com", send state-changing requests.
// Other cross-origin browser requests with methods other than GET, HEAD and OPTIONS are rejected with 403.
func TrustedOrigins(origins ...string) RouterOption {
	return func(t *table) {
		for _, o := range origins {
			if err := t.csrf.AddTrustedOrigin(o); err != nil {
				t.errs = append(t.errs, fmt.Errorf("web: TrustedOrigins: %w", err))
			}
		}
	}
}

// BodyLimit sets the request body limit in bytes for every route, DefaultMaxBodySize by default.
// A typed route can set its own limit with MaxBodySize.
func BodyLimit(n int64) RouterOption {
	return func(t *table) {
		if n <= 0 {
			t.errs = append(t.errs, fmt.Errorf("web: BodyLimit %d must be positive", n))
			return
		}
		t.maxBody = n
	}
}

// setSecurityHeaders adds the default security headers; handlers may override them.
func setSecurityHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
}

// limitBody caps how much of the request body a native handler can read; reading past the limit fails with *http.MaxBytesError.
func limitBody(h Handler, n int64) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		r2 := *r
		r2.Body = http.MaxBytesReader(w, r.Body, n)
		return h(w, &r2)
	}
}
