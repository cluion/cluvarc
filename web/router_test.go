package web_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/logging"
	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

func text(s string) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		_, err := w.Write([]byte(s + r.PathValue("id")))
		return err
	}
}

func TestRouterMatchesMethodsAndPathParams(t *testing.T) {
	r, _ := newRouter()
	r.Get("/users/{id}", text("show "))
	r.Delete("/users/{id}", text("delete "))
	h := mustHandler(t, r)

	if rec := request(h, http.MethodGet, "/users/7", ""); rec.Body.String() != "show 7" {
		t.Fatalf("GET body = %q", rec.Body)
	}
	if rec := request(h, http.MethodDelete, "/users/7", ""); rec.Body.String() != "delete 7" {
		t.Fatalf("DELETE body = %q", rec.Body)
	}
}

func TestUnmatchedRequestsGetProblemResponses(t *testing.T) {
	r, _ := newRouter()
	r.Get("/users", text("list"))
	h := mustHandler(t, r)

	rec := request(h, http.MethodGet, "/missing", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	decodeProblem(t, rec)

	rec = request(h, http.MethodPost, "/users", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("status = %d, Allow = %q, want 405 with GET, HEAD", rec.Code, rec.Header().Get("Allow"))
	}
	decodeProblem(t, rec)
}

func TestTrailingSlashMatchesOnlyThatPath(t *testing.T) {
	r, _ := newRouter()
	r.Get("/", text("home"))
	r.Group("/users", func(r *web.Router) {
		r.Get("", text("users"))
		r.Get("/", text("users slash"))
	})
	h := mustHandler(t, r)

	for target, want := range map[string]string{"/": "home", "/users": "users", "/users/": "users slash"} {
		if rec := request(h, http.MethodGet, target, ""); rec.Body.String() != want {
			t.Fatalf("GET %s body = %q, want %q", target, rec.Body, want)
		}
	}
	// A trailing slash is not a subtree, so deeper paths stay unmatched.
	for _, target := range []string{"/other", "/users/7"} {
		if rec := request(h, http.MethodGet, target, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", target, rec.Code)
		}
	}
}

func TestMiddlewareRunsOuterToInnerAndSeesErrors(t *testing.T) {
	var events []string
	mw := func(name string) web.Middleware {
		return func(next web.Handler) web.Handler {
			return func(w http.ResponseWriter, r *http.Request) error {
				events = append(events, name+" in")
				err := next(w, r)
				events = append(events, name+" out: "+errText(err))
				return err
			}
		}
	}
	boom := errors.New("boom")
	r, _ := newRouter()
	r.Use(mw("root"))
	r.Get("/public", text("ok"))
	r.Group("/admin", func(r *web.Router) {
		r.Use(mw("admin"))
		r.Get("/fail", func(http.ResponseWriter, *http.Request) error { return boom })
	})
	h := mustHandler(t, r)

	request(h, http.MethodGet, "/admin/fail", "")
	want := []string{"root in", "admin in", "admin out: boom", "root out: boom"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	events = nil
	request(h, http.MethodGet, "/public", "")
	if want := []string{"root in", "root out: "}; !slices.Equal(events, want) {
		t.Fatalf("group middleware leaked to the parent: events = %v, want %v", events, want)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestRegistrationErrorsAreReportedTogether(t *testing.T) {
	r, _ := newRouter()
	r.Get("/users/{id}", text(""))
	r.Get("/users/{name}", text(""))
	r.Use(func(next web.Handler) web.Handler { return next })
	r.Get("/x/{id", text(""))
	r.Get("no-slash", text(""))
	r.Handle("get", "/lower", text(""))
	r.Get("/nil", nil)
	r.Group("/bad/", func(*web.Router) {})
	r.Group("/nilfn", nil)
	r.Group("/g", func(r *web.Router) { r.Use(nil) })

	_, err := r.Handler()
	if err == nil {
		t.Fatal("Handler should fail")
	}
	msg := err.Error()
	for _, want := range []string{
		`web: GET /users/{name}: pattern "GET /users/{name}" conflicts with pattern "GET /users/{id}"`,
		`web: Use in "/" after routes were added`,
		"web: GET /x/{id: parsing",
		"web: GET no-slash: path must start with /",
		`web: get /lower: method "get" must be uppercase letters`,
		"web: GET /nil: nil handler",
		`web: group prefix "/bad/" must start with / and must not end with /`,
		`web: group "/nilfn": nil function`,
		`web: Use in "/g": nil middleware`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error is missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "registered at") {
		t.Errorf("error should not point inside the web package:\n%s", msg)
	}
}

func TestRoutesListsFullPathsInOrder(t *testing.T) {
	r, _ := newRouter()
	r.Get("/health", text(""))
	r.Group("/users", func(r *web.Router) {
		r.Get("", text(""))
		r.Put("/{id}", text(""))
		r.Patch("/{id}", text(""))
		r.Post("/", text(""))
	})
	want := []web.Route{
		{Method: "GET", Path: "/health"},
		{Method: "GET", Path: "/users"},
		{Method: "PUT", Path: "/users/{id}"},
		{Method: "PATCH", Path: "/users/{id}"},
		{Method: "POST", Path: "/users/{$}"},
	}
	if got := r.Routes(); !slices.Equal(got, want) {
		t.Fatalf("Routes = %v, want %v", got, want)
	}
}

func TestPrefixJoinsGroups(t *testing.T) {
	r, _ := newRouter()
	got := []string{r.Prefix()}
	r.Group("/api", func(r *web.Router) {
		r.Group("/billing", func(r *web.Router) { got = append(got, r.Prefix()) })
		r.Group("", func(r *web.Router) { got = append(got, r.Prefix()) })
	})
	if want := []string{"", "/api/billing", "/api"}; !slices.Equal(got, want) {
		t.Fatalf("Prefix = %q, want %q", got, want)
	}
}

func TestRouterIsFrozenAfterHandler(t *testing.T) {
	r, _ := newRouter()
	r.Get("/a", text(""))
	h1 := mustHandler(t, r)
	if h2 := mustHandler(t, r); h1 != h2 {
		t.Fatal("Handler should return the same handler once built")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("registering after Handler should panic")
		}
	}()
	r.Get("/b", text(""))
}

func TestErrorAdapter(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantDetail string
		wantFields validation.Errors
		wantLog    string
	}{
		{"http error", web.NewError(http.StatusNotFound, "user not found"), 404, "user not found", nil, ""},
		{"validation errors", validation.Errors{{Field: "name", Message: "is required"}}, 422, "", validation.Errors{{Field: "name", Message: "is required"}}, ""},
		{"wrapped validation errors", errors.Join(errors.New("ctx"), validation.Errors{{Field: "a", Message: "b"}}), 422, "", validation.Errors{{Field: "a", Message: "b"}}, ""},
		{"internal cause is not sent", &web.Error{Status: http.StatusConflict, Detail: "taken", Err: errors.New("db secret")}, 409, "taken", nil, ""},
		{"plain error", errors.New("db secret"), 500, "", nil, "db secret"},
		{"server http error is logged", &web.Error{Status: http.StatusBadGateway, Err: errors.New("upstream secret")}, 502, "", nil, "upstream secret"},
		{"invalid status", &web.Error{Status: http.StatusOK}, 500, "", nil, "web: 200 OK"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, logs := newRouter()
			r.Get("/", func(http.ResponseWriter, *http.Request) error { return tt.err })
			rec := request(mustHandler(t, r), http.MethodGet, "/", "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			p := decodeProblem(t, rec)
			if p.Detail != tt.wantDetail || !slices.Equal(p.Errors, tt.wantFields) {
				t.Fatalf("problem = %+v, want detail %q and fields %v", p, tt.wantDetail, tt.wantFields)
			}
			if strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("response leaks the internal cause: %s", rec.Body)
			}
			if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
				t.Fatalf("log = %q, want it to contain %q", logs, tt.wantLog)
			}
		})
	}
}

func TestPanicBecomesInternalServerError(t *testing.T) {
	r, logs := newRouter()
	r.Get("/", func(http.ResponseWriter, *http.Request) error { panic("kaboom") })
	rec := request(mustHandler(t, r), http.MethodGet, "/", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	decodeProblem(t, rec)
	if strings.Contains(rec.Body.String(), "kaboom") {
		t.Fatalf("response leaks the panic value: %s", rec.Body)
	}
	if !strings.Contains(logs.String(), "kaboom") || !strings.Contains(logs.String(), "stack=") {
		t.Fatalf("log should include the panic value and stack: %s", logs)
	}
}

func TestRequestIDIsSentAndLogged(t *testing.T) {
	logs := &logBuffer{}
	r := web.NewRouter(logging.New(logs))
	r.Get("/", func(http.ResponseWriter, *http.Request) error { return errors.New("db down") })
	h := mustHandler(t, r)
	first := request(h, http.MethodGet, "/", "").Header().Get("X-Request-Id")
	second := request(h, http.MethodGet, "/missing", "").Header().Get("X-Request-Id")
	if first == "" || second == "" || first == second {
		t.Fatalf("request IDs = %q and %q, want two different IDs", first, second)
	}
	if !strings.Contains(logs.String(), "request_id="+first) {
		t.Fatalf("the failure log lacks request_id=%s: %s", first, logs)
	}
}

func TestRequestIDForHandlers(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.RenderErrors(func(w http.ResponseWriter, r *http.Request, p web.Problem) error {
		w.WriteHeader(p.Status)
		_, err := io.WriteString(w, web.RequestID(r.Context()))
		return err
	}))
	r.Get("/native", func(w http.ResponseWriter, r *http.Request) error {
		_, err := io.WriteString(w, web.RequestID(r.Context()))
		return err
	})
	web.Get(r, "/typed", func(ctx context.Context, _ struct{}) (string, error) { return web.RequestID(ctx), nil })
	h := mustHandler(t, r)
	for _, target := range []string{"/native", "/typed", "/missing"} {
		rec := request(h, http.MethodGet, target, "")
		if id := rec.Header().Get("X-Request-Id"); id == "" || !strings.Contains(rec.Body.String(), id) {
			t.Errorf("GET %s: body = %q, want the request ID %q", target, rec.Body, id)
		}
	}
	if id := web.RequestID(context.Background()); id != "" {
		t.Errorf("RequestID outside a request = %q, want empty", id)
	}
}

func TestProxyRequestID(t *testing.T) {
	logs := &logBuffer{}
	r := web.NewRouter(logging.New(logs), web.TrustedProxies("192.0.2.1"), web.ProxyRequestID())
	r.Get("/", func(w http.ResponseWriter, r *http.Request) error { return errors.New("db down") })
	h := mustHandler(t, r)
	send := func(remote string, ids ...string) string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		for _, id := range ids {
			req.Header.Add("X-Request-Id", id)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Header().Get("X-Request-Id")
	}
	long := strings.Repeat("a", 128)
	for _, tt := range []struct {
		name, remote string
		ids          []string
		keep         string
	}{
		{"from the proxy", "192.0.2.1:4000", []string{"edge-42"}, "edge-42"},
		{"the proxy's after the client's", "192.0.2.1:4000", []string{"client", "edge-43"}, "edge-43"},
		{"128 bytes", "192.0.2.1:4000", []string{long}, long},
		{"from a client", "198.51.100.7:4000", []string{"chosen"}, ""},
		{"none", "192.0.2.1:4000", nil, ""},
		{"empty", "192.0.2.1:4000", []string{""}, ""},
		{"space", "192.0.2.1:4000", []string{"a b"}, ""},
		{"not ASCII", "192.0.2.1:4000", []string{"é"}, ""},
		{"too long", "192.0.2.1:4000", []string{long + "a"}, ""},
	} {
		got := send(tt.remote, tt.ids...)
		if tt.keep != "" && got != tt.keep || tt.keep == "" && (len(got) != 32 || slices.Contains(tt.ids, got)) {
			t.Errorf("%s: X-Request-Id = %q, want %q or a new ID", tt.name, got, tt.keep)
		}
	}
	if !strings.Contains(logs.String(), "request_id=edge-42") {
		t.Errorf("the failure log lacks the proxy's ID: %s", logs)
	}

	// TrustedProxies alone does not keep the proxy's ID.
	r = web.NewRouter(slog.New(slog.DiscardHandler), web.TrustedProxies("192.0.2.1"))
	h = mustHandler(t, r)
	if got := send("192.0.2.1:4000", "edge-44"); got == "edge-44" {
		t.Errorf("X-Request-Id = %q without ProxyRequestID, want a new ID", got)
	}
	if _, err := web.NewRouter(slog.New(slog.DiscardHandler), web.ProxyRequestID()).Handler(); err == nil || !strings.Contains(err.Error(), "TrustedProxies") {
		t.Errorf("Handler error = %v, want one about TrustedProxies", err)
	}
}

func TestErrorAfterResponseStartedClosesTheConnection(t *testing.T) {
	tests := map[string]web.Handler{
		"write": func(w http.ResponseWriter, r *http.Request) error {
			_, _ = w.Write([]byte("partial"))
			return errors.New("late failure")
		},
		"flush": func(w http.ResponseWriter, r *http.Request) error {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 64<<10))
			if err := http.NewResponseController(w).Flush(); err != nil {
				return err
			}
			return errors.New("late failure")
		},
	}
	for name, h := range tests {
		t.Run(name, func(t *testing.T) {
			r, logs := newRouter()
			r.Get("/", h)
			srv := httptest.NewServer(mustHandler(t, r))
			defer srv.Close()
			resp, err := srv.Client().Get(srv.URL)
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if err == nil {
				t.Fatal("the client read a complete response although the handler failed")
			}
			if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "late failure") {
				t.Fatalf("log = %q, want the late error at error level", logs)
			}
		})
	}
}

func TestClientErrorCauseIsLoggedAtDebug(t *testing.T) {
	logs := &logBuffer{}
	r := web.NewRouter(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r.Get("/", func(http.ResponseWriter, *http.Request) error {
		return &web.Error{Status: http.StatusConflict, Detail: "taken", Err: errors.New("unique violation")}
	})
	if rec := request(mustHandler(t, r), http.MethodGet, "/", ""); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if !strings.Contains(logs.String(), "level=DEBUG") || !strings.Contains(logs.String(), "unique violation") {
		t.Fatalf("log = %q, want the cause at debug level", logs)
	}
}

func TestErrorResponseDropsContentHeaders(t *testing.T) {
	r, _ := newRouter()
	r.Use(func(next web.Handler) web.Handler {
		return func(w http.ResponseWriter, req *http.Request) error {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("X-Frame-Options", "DENY")
			return next(w, req)
		}
	})
	r.Get("/", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Sat, 05 Dec 2026 00:00:00 GMT")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", "12345")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="a.png"`)
		return web.NewError(http.StatusNotFound, "gone")
	})
	rec := request(mustHandler(t, r), http.MethodGet, "/", "")
	for _, name := range []string{"Cache-Control", "ETag", "Last-Modified", "Content-Length", "Content-Encoding", "Content-Disposition"} {
		if v := rec.Header().Get(name); v != "" {
			t.Errorf("%s = %q on a 404", name, v)
		}
	}
	if p := decodeProblem(t, rec); p.Detail != "gone" {
		t.Errorf("problem = %+v, want detail gone", p)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("other headers set by middleware must stay")
	}
}

func TestErrorHeaders(t *testing.T) {
	html := web.RenderErrors(func(w http.ResponseWriter, _ *http.Request, p web.Problem) error {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(p.Status)
		return nil
	})
	for name, opts := range map[string][]web.RouterOption{"problem": nil, "renderer": {html}} {
		t.Run(name, func(t *testing.T) {
			r := web.NewRouter(slog.New(slog.DiscardHandler), opts...)
			r.Get("/", func(w http.ResponseWriter, _ *http.Request) error {
				w.Header().Set("Retry-After", "5")
				w.Header().Set("Cache-Control", "max-age=60")
				err := &web.Error{Status: http.StatusServiceUnavailable, Detail: "down for maintenance", Header: http.Header{
					"Retry-After":   {"120"},
					"cache-control": {"no-store"},
				}}
				return fmt.Errorf("wrapped: %w", err)
			})
			rec := request(mustHandler(t, r), http.MethodGet, "/", "")
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			// The error's headers replace the handler's, and apply after the router drops the handler's caching headers.
			if got := rec.Header().Values("Retry-After"); !slices.Equal(got, []string{"120"}) {
				t.Errorf("Retry-After = %q, want only 120", got)
			}
			if got := rec.Header().Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) {
				t.Errorf("Cache-Control = %q, want only no-store", got)
			}
		})
	}
}

func TestRendererThatFlushedGetsNoProblemAppended(t *testing.T) {
	render := func(w http.ResponseWriter, _ *http.Request, p web.Problem) error {
		w.Header().Set("Content-Type", "text/html")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return err
		}
		return errors.New("template failed after flushing")
	}
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.RenderErrors(render))
	r.Get("/", func(http.ResponseWriter, *http.Request) error { return web.NewError(http.StatusNotFound, "gone") })
	rec := request(mustHandler(t, r), http.MethodGet, "/", "")
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want nothing after the renderer flushed", rec.Body)
	}
}

func TestJSONEncodingErrorLeavesResponseUntouched(t *testing.T) {
	r, _ := newRouter()
	r.Get("/", func(w http.ResponseWriter, r *http.Request) error {
		return web.JSON(w, http.StatusOK, map[string]any{"bad": make(chan int)})
	})
	rec := request(mustHandler(t, r), http.MethodGet, "/", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	decodeProblem(t, rec)
}

func TestRenderErrorsCoversEveryErrorResponse(t *testing.T) {
	type userKey struct{}
	render := func(w http.ResponseWriter, r *http.Request, p web.Problem) error {
		user, _ := r.Context().Value(userKey{}).(string)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(p.Status)
		_, err := fmt.Fprintf(w, "<p>%d|%s|%s</p>", p.Status, p.Detail, user)
		return err
	}
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.RenderErrors(render))
	seen := func(name string) web.Middleware {
		return func(next web.Handler) web.Handler {
			return func(w http.ResponseWriter, req *http.Request) error {
				w.Header().Add("X-Seen", name)
				return next(w, req.WithContext(context.WithValue(req.Context(), userKey{}, "ada")))
			}
		}
	}
	r.Use(seen("root"))
	r.Get("/forbidden", func(http.ResponseWriter, *http.Request) error { return web.NewError(http.StatusForbidden, "not yours") })
	r.Get("/panic", func(http.ResponseWriter, *http.Request) error { panic("bug") })
	r.Post("/form", func(http.ResponseWriter, *http.Request) error { return nil })
	r.Group("/admin", func(r *web.Router) {
		r.Use(seen("group"))
		r.Get("/home", text("admin"))
	})
	h := mustHandler(t, r)
	crossSite := httptest.NewRequest(http.MethodPost, "/form", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	for _, tt := range []struct {
		req  *http.Request
		code int
		body string
	}{
		{httptest.NewRequest(http.MethodGet, "/forbidden", nil), 403, "<p>403|not yours|ada</p>"},
		{httptest.NewRequest(http.MethodGet, "/panic", nil), 500, "<p>500||ada</p>"},
		{httptest.NewRequest(http.MethodGet, "/missing", nil), 404, "<p>404||ada</p>"},
		{httptest.NewRequest(http.MethodGet, "/admin/missing", nil), 404, "<p>404||ada</p>"},
		{httptest.NewRequest(http.MethodDelete, "/forbidden", nil), 405, "<p>405||ada</p>"},
		{crossSite, 403, "<p>403|cross-origin request rejected|ada</p>"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, tt.req)
		if rec.Code != tt.code || rec.Body.String() != tt.body || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s %s = %d %q (%s), want %d %q", tt.req.Method, tt.req.URL.Path, rec.Code, rec.Body, rec.Header().Get("Content-Type"), tt.code, tt.body)
		}
		if tt.code == 405 && rec.Header().Get("Allow") == "" {
			t.Error("405 lost its Allow header")
		}
		// The router's own middleware runs once for every response, and a group's never runs for a path no route matches.
		if got := rec.Header().Values("X-Seen"); !slices.Equal(got, []string{"root"}) {
			t.Errorf("%s %s ran middleware %q, want the router's once", tt.req.Method, tt.req.URL.Path, got)
		}
	}
}

func TestFailedRendererFallsBackToProblem(t *testing.T) {
	for name, render := range map[string]web.ErrorRenderer{
		"error":   func(http.ResponseWriter, *http.Request, web.Problem) error { return errors.New("template missing") },
		"nothing": func(http.ResponseWriter, *http.Request, web.Problem) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			logs := &logBuffer{}
			r := web.NewRouter(slog.New(slog.NewTextHandler(logs, nil)), web.RenderErrors(render))
			r.Get("/", func(http.ResponseWriter, *http.Request) error { return web.NewError(http.StatusNotFound, "gone") })
			rec := request(mustHandler(t, r), http.MethodGet, "/", "")
			if p := decodeProblem(t, rec); rec.Code != 404 || p.Detail != "gone" {
				t.Fatalf("status = %d, problem = %+v; want the problem response", rec.Code, p)
			}
			if name == "error" && !strings.Contains(logs.String(), "template missing") {
				t.Fatalf("log = %q, want the renderer's error", logs)
			}
		})
	}
}
