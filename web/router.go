package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Route describes a registered route.
type Route struct {
	Method string
	Path   string
}

// Router registers routes and middleware on top of http.ServeMux; groups share one route table.
// Registration errors are collected and reported by Handler, so a bad route never fails silently.
// A Router is meant to be set up by one goroutine; Handler freezes it.
type Router struct {
	table   *table
	prefix  string
	mws     []Middleware
	maxBody int64 // 0 uses the table's
	routed  bool
}

type table struct {
	log     *slog.Logger
	render  ErrorRenderer
	csrf    *http.CrossOriginProtection
	cors    *cors
	proxies []netip.Prefix
	proxyID bool
	maxBody int64
	routes  []route
	errs    []error
	handler http.Handler
	rejects map[int]http.Handler // by status, the answers to requests no route takes
}

type route struct {
	method  string
	path    string
	h       Handler
	mws     []Middleware
	maxBody int64
	static  string // the prefix of the Static call that added it
}

// NewRouter creates a Router; log receives server errors and panics from handlers.
// Every response gets the default security headers, cross-origin browser requests that change state are rejected, and request bodies are limited; options adjust the last two.
// Option errors are reported by Handler.
func NewRouter(log *slog.Logger, opts ...RouterOption) *Router {
	if log == nil {
		panic("web: NewRouter requires a logger")
	}
	t := &table{log: log, csrf: http.NewCrossOriginProtection(), maxBody: DefaultBodyLimit}
	for _, opt := range opts {
		if opt == nil {
			t.errs = append(t.errs, errors.New("web: NewRouter: nil option"))
			continue
		}
		opt(t)
	}
	return &Router{table: t}
}

// Use adds middleware to this router or group; the first added runs outermost.
// It must be called before any route or group is added here, so the middleware order is fixed and visible.
// Middleware added to the router itself, outside any group, also runs for paths and methods no route matches and for rejected cross-origin requests, so their error responses get the headers and request values it adds; no handler runs for them.
func (r *Router) Use(mws ...Middleware) {
	r.checkOpen()
	if r.routed {
		r.fail(fmt.Errorf("web: Use in %q after routes were added; add middleware first", r.where()))
		return
	}
	if slices.ContainsFunc(mws, func(mw Middleware) bool { return mw == nil }) {
		r.fail(fmt.Errorf("web: Use in %q: nil middleware", r.where()))
		return
	}
	r.mws = append(r.mws, mws...)
}

// Group adds routes under prefix; middleware added inside fn applies only to the group and runs after the parent's.
// An empty prefix groups routes only to share middleware.
func (r *Router) Group(prefix string, fn func(r *Router)) {
	r.checkOpen()
	r.routed = true
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/")) {
		r.fail(fmt.Errorf("web: group prefix %q must start with / and must not end with /", prefix))
		return
	}
	if fn == nil {
		r.fail(fmt.Errorf("web: group %q: nil function", r.prefix+prefix))
		return
	}
	fn(&Router{table: r.table, prefix: r.prefix + prefix, mws: slices.Clip(r.mws), maxBody: r.maxBody})
}

// Prefix returns the prefixes of the groups r is in, joined, such as "/api/billing"; it is "" outside any group.
// A module reads it in its routes method to build URLs of its own, such as a Location header.
func (r *Router) Prefix() string { return r.prefix }

// BodyLimit sets the request body limit in bytes for the routes added here and in this router's groups, in place of the router-wide BodyLimit option.
// It lets a group of upload routes take larger bodies while every other route keeps the default; a typed route's RouteBodyLimit still takes precedence.
// Like Use, it must be called before any route or group is added here.
func (r *Router) BodyLimit(n int64) {
	r.checkOpen()
	switch {
	case r.routed:
		r.fail(fmt.Errorf("web: BodyLimit in %q after routes were added; set it first", r.where()))
	case n <= 0:
		r.fail(fmt.Errorf("web: BodyLimit %d in %q must be positive", n, r.where()))
	default:
		r.maxBody = n
	}
}

func (r *Router) bodyLimit() int64 {
	if r.maxBody > 0 {
		return r.maxBody
	}
	return r.table.maxBody
}

// Get registers a native handler for GET, which also answers HEAD.
func (r *Router) Get(path string, h Handler) { r.Handle(http.MethodGet, path, h) }

// Post registers a native handler for POST.
func (r *Router) Post(path string, h Handler) { r.Handle(http.MethodPost, path, h) }

// Put registers a native handler for PUT.
func (r *Router) Put(path string, h Handler) { r.Handle(http.MethodPut, path, h) }

// Patch registers a native handler for PATCH.
func (r *Router) Patch(path string, h Handler) { r.Handle(http.MethodPatch, path, h) }

// Delete registers a native handler for DELETE.
func (r *Router) Delete(path string, h Handler) { r.Handle(http.MethodDelete, path, h) }

// Handle registers a native handler for method and path.
// The path is appended to the group prefix and uses http.ServeMux wildcards such as {id} and {path...}.
// A path ending in / matches only that exact path; use a {name...} wildcard to match a subtree.
func (r *Router) Handle(method, path string, h Handler) {
	r.add(method, path, func(string) (Handler, int64, error) {
		if h == nil {
			return nil, 0, errors.New("nil handler")
		}
		return limitBody(h, r.bodyLimit()), r.bodyLimit(), nil
	})
}

// add registers the handler that build returns, with the body limit that applies to the route's middleware too.
func (r *Router) add(method, path string, build func(full string) (Handler, int64, error)) {
	r.checkOpen()
	r.routed = true
	full, err := r.join(method, path)
	var h Handler
	var maxBody int64
	if err == nil {
		h, maxBody, err = build(full)
	}
	if err != nil {
		r.fail(fmt.Errorf("web: %s %s: %w", method, r.prefix+path, err))
		return
	}
	r.table.routes = append(r.table.routes, route{method: method, path: full, h: h, mws: r.mws, maxBody: maxBody})
}

func (r *Router) join(method, path string) (string, error) {
	if method == "" || strings.ContainsFunc(method, func(c rune) bool { return c < 'A' || c > 'Z' }) {
		return "", fmt.Errorf("method %q must be uppercase letters", method)
	}
	full := r.prefix + path
	if !strings.HasPrefix(full, "/") {
		return "", errors.New("path must start with /")
	}
	if strings.HasSuffix(full, "/") {
		full += "{$}"
	}
	return full, nil
}

// Routes lists the registered routes in registration order.
func (r *Router) Routes() []Route {
	routes := make([]Route, len(r.table.routes))
	for i, rt := range r.table.routes {
		routes[i] = Route{Method: rt.method, Path: rt.path}
	}
	return routes
}

// Handler freezes the routes and returns the http.Handler.
// It returns every registration error together, including conflicts that http.ServeMux detects.
func (r *Router) Handler() (http.Handler, error) {
	t := r.table
	if t.handler != nil {
		return t.handler, nil
	}
	errs := slices.Clone(t.errs)
	if t.proxyID && len(t.proxies) == 0 {
		errs = append(errs, errors.New("web: ProxyRequestID needs TrustedProxies to name the proxies"))
	}
	mux := http.NewServeMux()
	for _, rt := range t.routes {
		if err := register(mux, rt, t); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	t.rejects = make(map[int]http.Handler)
	for _, e := range []*Error{NewError(http.StatusNotFound, ""), NewError(http.StatusMethodNotAllowed, ""), NewError(http.StatusForbidden, "cross-origin request rejected")} {
		t.rejects[e.Status] = endpoint{h: t.chain(func(http.ResponseWriter, *http.Request) error { return e }, r.mws), t: t, maxBody: t.maxBody}
	}
	t.handler = rootHandler{mux: mux, t: t}
	return t.handler, nil
}

// registeredAt matches the registration site that http.ServeMux adds to conflict messages; it always points inside this package.
var registeredAt = regexp.MustCompile(` \(registered at [^)]*\)`)

func register(mux *http.ServeMux, rt route, t *table) (err error) {
	// http.ServeMux panics on invalid or conflicting patterns; report them as errors instead.
	defer func() {
		if p := recover(); p != nil {
			msg := registeredAt.ReplaceAllString(fmt.Sprint(p), "")
			// The app did not write Static's patterns, so name the Static call that added them.
			seen := make(map[string]bool)
			for _, o := range t.routes {
				if q := strconv.Quote(o.method + " " + o.path); o.static != "" && !seen[q] {
					seen[q] = true
					msg = strings.ReplaceAll(msg, q, fmt.Sprintf("%s (Static %q)", q, o.static))
				}
			}
			err = fmt.Errorf("web: %s %s: %s", rt.method, rt.path, msg)
		}
	}()
	mux.Handle(rt.method+" "+rt.path, endpoint{h: t.chain(rt.h, rt.mws), t: t, maxBody: rt.maxBody})
	return nil
}

// chain wraps h in mws, the first outermost.
func (t *table) chain(h Handler, mws []Middleware) Handler {
	if t.render != nil {
		h = recordReached(h)
	}
	for _, mw := range slices.Backward(mws) {
		h = mw(h)
	}
	return h
}

func (r *Router) checkOpen() {
	if r.table.handler != nil {
		panic("web: routes cannot change after Handler was called")
	}
}

func (r *Router) fail(err error) {
	r.table.errs = append(r.table.errs, err)
}

func (r *Router) where() string {
	if r.prefix == "" {
		return "/"
	}
	return r.prefix
}
