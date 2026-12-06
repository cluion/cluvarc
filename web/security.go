package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// RouterOption configures a Router.
type RouterOption func(*table)

// TrustedOrigins lets browsers on these origins, such as "https://app.example.com", send state-changing requests.
// Other cross-origin browser requests with methods other than GET, HEAD and OPTIONS are rejected with 403.
// It applies to every route and adds no CORS headers; an origin must match the browser's Origin header exactly, in lower case.
// Handler reports an origin that no browser sends, such as one with a wildcard or the scheme's default port.
func TrustedOrigins(origins ...string) RouterOption {
	return func(t *table) {
		for _, o := range origins {
			err := t.csrf.AddTrustedOrigin(o)
			if err == nil {
				err = checkOrigin(o)
			}
			if err != nil {
				t.errs = append(t.errs, fmt.Errorf("web: TrustedOrigins: %w", err))
			}
		}
	}
}

// checkOrigin rejects an origin that AddTrustedOrigin accepts but would never match, since browsers send it in another form.
func checkOrigin(o string) error {
	u, _ := url.Parse(o) // AddTrustedOrigin has parsed it
	switch {
	case strings.Contains(o, "*"):
		return fmt.Errorf("invalid origin %q: wildcards are not supported; list each origin", o)
	case strings.ContainsFunc(o, func(r rune) bool { return r >= utf8.RuneSelf || 'A' <= r && r <= 'Z' }):
		return fmt.Errorf("invalid origin %q: browsers send it in lower case, with an internationalized host in punycode", o)
	case u.Scheme == "http" && u.Port() == "80" || u.Scheme == "https" && u.Port() == "443":
		return fmt.Errorf("invalid origin %q: browsers leave out the default port", o)
	}
	return nil
}

// BodyLimit sets the request body limit in bytes for every route, DefaultBodyLimit by default.
// A typed route can set its own limit with RouteBodyLimit.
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
// The header values are shared, so setting them allocates nothing.
// Header.Set and Header.Add replace or copy a value of length 1 and never change it.
var (
	nosniff        = []string{"nosniff"}
	frameDeny      = []string{"DENY"}
	referrerPolicy = []string{"strict-origin-when-cross-origin"}
)

func setSecurityHeaders(h http.Header) {
	h["X-Content-Type-Options"] = nosniff
	h["X-Frame-Options"] = frameDeny
	h["Referrer-Policy"] = referrerPolicy
}

// limitBody caps how much of the request body a native handler can read; reading past the limit fails with *http.MaxBytesError.
func limitBody(h Handler, n int64) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		r2 := *r
		r2.Body = http.MaxBytesReader(w, r.Body, n)
		return h(w, &r2)
	}
}
