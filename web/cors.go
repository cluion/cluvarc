package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CORSPolicy says which scripts on other origins may call the app and read the responses; CORS applies it.
type CORSPolicy struct {
	// Origins, such as "https://app.example.com", are written as TrustedOrigins takes them, which they are trusted as too.
	Origins []string
	// Credentials lets those scripts send cookies, such as the session cookie, when they ask to, as fetch does with credentials: "include".
	Credentials bool
	// Expose names response headers that scripts may read besides the basic ones, such as "Retry-After" or "X-Request-Id".
	Expose []string
	// MaxAge is how long a browser may reuse a preflight answer for a URL; without it, browsers ask again after 5 seconds, and Chrome keeps one 2 hours at most.
	MaxAge time.Duration
}

// CORS lets scripts on the policy's origins send any request, with any headers, to every route and read the response, following the CORS protocol.
// The router answers their preflight requests with 204 itself, so routes need no OPTIONS handler.
// Their state-changing requests pass the cross-origin check, as with TrustedOrigins.
// Wildcards are not supported: list each origin.
func CORS(p CORSPolicy) RouterOption {
	return func(t *table) {
		var errs []error
		if t.cors != nil {
			errs = append(errs, errors.New("set more than once"))
		}
		if len(p.Origins) == 0 {
			errs = append(errs, errors.New("no origins"))
		}
		for _, o := range p.Origins {
			err := t.csrf.AddTrustedOrigin(o)
			if err == nil {
				err = checkOrigin(o)
			}
			errs = append(errs, err)
		}
		for _, h := range p.Expose {
			if h == "" || strings.ContainsAny(h, " \t\r\n,:") {
				errs = append(errs, fmt.Errorf("invalid header name %q in Expose", h))
			}
		}
		if p.MaxAge < 0 {
			errs = append(errs, fmt.Errorf("negative MaxAge %s", p.MaxAge))
		}
		if err := errors.Join(errs...); err != nil {
			t.errs = append(t.errs, fmt.Errorf("web: CORS: %w", err))
			return
		}
		t.cors = &cors{
			origins:     slices.Clone(p.Origins),
			credentials: p.Credentials,
			expose:      strings.Join(p.Expose, ", "),
			maxAge:      strconv.FormatInt(int64(p.MaxAge/time.Second), 10),
		}
	}
}

type cors struct {
	origins     []string
	credentials bool
	expose      string
	maxAge      string
}

// serve adds the CORS headers for r's origin and reports whether it answered r as a preflight request.
func (c *cors) serve(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	// The headers depend on Origin, so a cache must not give one origin's response to another.
	h.Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if !slices.Contains(c.origins, origin) {
		return false
	}
	h.Set("Access-Control-Allow-Origin", origin)
	if c.credentials {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	method := r.Header.Get("Access-Control-Request-Method")
	if r.Method != http.MethodOptions || method == "" {
		if c.expose != "" {
			h.Set("Access-Control-Expose-Headers", c.expose)
		}
		return false
	}
	h.Add("Vary", "Access-Control-Request-Method, Access-Control-Request-Headers")
	h.Set("Access-Control-Allow-Methods", method)
	if headers := r.Header.Get("Access-Control-Request-Headers"); headers != "" {
		h.Set("Access-Control-Allow-Headers", headers)
	}
	if c.maxAge != "0" {
		h.Set("Access-Control-Max-Age", c.maxAge)
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}
