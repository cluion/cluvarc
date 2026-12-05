package web_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.cluion.com/cluvarc/logging"
	"go.cluion.com/cluvarc/validation"
	"go.cluion.com/cluvarc/web"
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
	r := web.NewRouter(logging.New(logs, logging.Options{}))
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

func TestErrorAfterResponseStartedIsOnlyLogged(t *testing.T) {
	tests := map[string]web.Handler{
		"write": func(w http.ResponseWriter, r *http.Request) error {
			_, _ = w.Write([]byte("partial"))
			return errors.New("late failure")
		},
		"flush": func(w http.ResponseWriter, r *http.Request) error {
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
			rec := httptest.NewRecorder()
			mustHandler(t, r).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "title") {
				t.Fatalf("status = %d, body = %q; the error response must not follow content", rec.Code, rec.Body)
			}
			if !strings.Contains(logs.String(), "late failure") {
				t.Fatalf("log = %q, want the late error", logs)
			}
		})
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
