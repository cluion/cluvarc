package web

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// RouterOption configures a Router.
type RouterOption func(*table)

// TrustedOrigins lets browsers on these origins, such as "https://app.example.com", send state-changing requests.
// Other cross-origin browser requests with methods other than GET, HEAD and OPTIONS are rejected with 403.
// It applies to every route and adds no CORS headers, which CORS does; an origin must match the browser's Origin header exactly, in lower case.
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

// TrustedProxies names the reverse proxies whose X-Forwarded-For header the router believes, as addresses such as "127.0.0.1" or networks such as "10.0.0.0/8".
// For a request from one of them, the router sets r.RemoteAddr to the client the header names, with port 0, so ClientIP, RateLimit and handlers see the client instead of the proxy.
// The header is read from the right, past trusted proxies, so a client outside them cannot choose its address by sending the header itself.
// The proxy must add the address it received the request from, as nginx does with proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for.
// A request from another address, or without the header, keeps its RemoteAddr.
func TrustedProxies(proxies ...string) RouterOption {
	return func(t *table) {
		for _, p := range proxies {
			prefix, err := parseProxy(p)
			if err != nil {
				t.errs = append(t.errs, fmt.Errorf("web: TrustedProxies: %w", err))
				continue
			}
			t.proxies = append(t.proxies, prefix)
		}
	}
}

// ProxyRequestID keeps the X-Request-Id that a proxy named by TrustedProxies sends as the request's ID, so the proxy's log records and the app's share one ID.
// The proxy must set the header on every request, replacing any the client sent, as nginx does with proxy_set_header X-Request-Id $request_id; otherwise clients choose their IDs.
// A request from another address, or with an ID that is empty, longer than 128 bytes or not visible ASCII, gets a new ID.
// Handler reports ProxyRequestID without TrustedProxies.
func ProxyRequestID() RouterOption {
	return func(t *table) { t.proxyID = true }
}

// parseProxy reads an address, or a network in CIDR notation.
func parseProxy(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	ip = ip.Unmap().WithZone("")
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

// clientAddr returns r.RemoteAddr, or for a request from a trusted proxy the client that X-Forwarded-For names.
// An entry that is not an address ends the search at the last address read.
func (t *table) clientAddr(r *http.Request) string {
	addr := r.RemoteAddr
	if ap, err := netip.ParseAddrPort(addr); err != nil || !t.trusted(ap.Addr()) {
		return addr
	}
	lines := r.Header.Values("X-Forwarded-For")
	for i := len(lines) - 1; i >= 0; i-- {
		// Entries are taken from the right without splitting the line, since the client writes its left part.
		for rest := lines[i]; rest != ""; {
			hop := rest
			if j := strings.LastIndexByte(rest, ','); j >= 0 {
				rest, hop = rest[:j], rest[j+1:]
			} else {
				rest = ""
			}
			ip, ok := parseHop(strings.TrimSpace(hop))
			if !ok {
				return addr
			}
			addr = netip.AddrPortFrom(ip, 0).String()
			if !t.trusted(ip) {
				return addr
			}
		}
	}
	return addr
}

func (t *table) trusted(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	return slices.ContainsFunc(t.proxies, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// parseHop reads one X-Forwarded-For entry, an address with or without a port.
func parseHop(s string) (netip.Addr, bool) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Unmap(), true
	}
	ap, err := netip.ParseAddrPort(s)
	return ap.Addr().Unmap(), err == nil
}

// BodyLimit sets the request body limit in bytes for every route, DefaultBodyLimit by default.
// A group can set its own limit with Router.BodyLimit, and a typed route with RouteBodyLimit.
// A route's limit applies from before its middleware runs, so a middleware that reads the body, such as to check a signature, reads within it; a request no route matches gets the router-wide limit.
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
		defer removeFormFiles(&r2)
		return h(w, &r2)
	}
}

// removeFormFiles deletes the temporary files of r's multipart form.
// net/http does so only for the request it made, and handlers get copies of it.
func removeFormFiles(r *http.Request) {
	if r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll() // net/http ignores this error too; the files are in the system's temporary directory
	}
}
