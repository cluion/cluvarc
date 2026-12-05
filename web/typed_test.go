package web_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.cluion.com/cluvarc/validation"
	"go.cluion.com/cluvarc/web"
)

type updateUser struct {
	ID        int64  `path:"id"`
	Notify    bool   `query:"notify"`
	RequestID string `header:"x-request-id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
}

func (in updateUser) Validate() error {
	return validation.Check(
		validation.Field("name", in.Name, validation.Required),
		validation.Field("email", in.Email, validation.Email),
	)
}

func echo[T any](_ context.Context, in T) (T, error) { return in, nil }

func typedRouter(t testing.TB, register func(r *web.Router)) http.Handler {
	t.Helper()
	r, _ := newRouter()
	register(r)
	return mustHandler(t, r)
}

func TestTypedBindsEverySource(t *testing.T) {
	h := typedRouter(t, func(r *web.Router) { web.Put(r, "/users/{id}", echo[updateUser]) })
	req := httptest.NewRequest(http.MethodPut, "/users/7?notify=true", strings.NewReader(`{"name":"Ada","email":"ada@example.com"}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-Request-ID", "r-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status = %d, Content-Type = %q, body %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	var got updateUser
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := updateUser{ID: 7, Notify: true, RequestID: "r-1", Name: "Ada", Email: "ada@example.com"}
	if got != want {
		t.Fatalf("bound = %+v, want %+v", got, want)
	}
}

func TestTypedStatusOptions(t *testing.T) {
	type created struct {
		ID int64 `json:"id"`
	}
	type ref struct {
		ID int64 `path:"id"`
	}
	type empty struct{}
	h := typedRouter(t, func(r *web.Router) {
		web.Post(r, "/users", func(context.Context, empty) (created, error) { return created{ID: 9}, nil }, web.Status(http.StatusCreated))
		web.Delete(r, "/users/{id}", func(context.Context, ref) (struct{}, error) { return struct{}{}, nil }, web.Status(http.StatusNoContent))
	})

	rec := request(h, http.MethodPost, "/users", `{}`)
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"id":9}` {
		t.Fatalf("POST status = %d, body = %s", rec.Code, rec.Body)
	}
	rec = request(h, http.MethodDelete, "/users/9", "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("DELETE status = %d, body = %q", rec.Code, rec.Body)
	}
}

func TestTypedRejectsBadRequests(t *testing.T) {
	type page struct {
		Page int    `query:"page"`
		Term string `query:"q"`
	}
	h := typedRouter(t, func(r *web.Router) {
		web.Put(r, "/users/{id}", echo[updateUser], web.RouteBodyLimit(64))
		web.Get(r, "/pages", echo[page])
	})
	tests := []struct {
		name        string
		method      string
		target      string
		contentType string
		body        string
		wantStatus  int
		wantDetail  string
	}{
		{"wrong content type", "PUT", "/users/1", "text/plain", `{"name":"Ada"}`, 415, "request body must be application/json"},
		{"empty body", "PUT", "/users/1", "application/json", ``, 400, "request body is empty or incomplete"},
		{"unknown field", "PUT", "/users/1", "application/json", `{"nmae":"Ada"}`, 400, `unknown field "nmae"`},
		{"body cannot set a path field", "PUT", "/users/1", "application/json", `{"name":"Ada","ID":2}`, 400, `unknown field "ID"`},
		{"field names are case sensitive", "PUT", "/users/1", "application/json", `{"Name":"Ada"}`, 400, `unknown field "Name"`},
		{"wrong type", "PUT", "/users/1", "application/json", `{"name":1}`, 400, `field "name" has the wrong type`},
		{"not an object", "PUT", "/users/1", "application/json", `[]`, 400, "request body must be a JSON object"},
		{"trailing data", "PUT", "/users/1", "application/json", `{"name":"Ada"} {}`, 400, "request body is not valid JSON"},
		{"duplicate member", "PUT", "/users/1", "application/json", `{"name":"Ada","name":"Bob"}`, 400, "request body is not valid JSON"},
		{"too large", "PUT", "/users/1", "application/json", `{"name":"` + strings.Repeat("a", 100) + `"}`, 413, "request body is too large"},
		{"invalid path value", "PUT", "/users/abc", "application/json", `{"name":"Ada"}`, 400, `invalid path parameter "id"`},
		{"invalid query value", "GET", "/pages?page=x", "", ``, 400, `invalid query parameter "page"`},
		{"repeated query value", "GET", "/pages?page=1&page=2", "", ``, 400, `query parameter "page" must not be repeated`},
		{"invalid UTF-8", "GET", "/pages?q=%85", "", ``, 400, `query parameter "q" must be valid UTF-8`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if p := decodeProblem(t, rec); p.Detail != tt.wantDetail {
				t.Fatalf("detail = %q, want %q", p.Detail, tt.wantDetail)
			}
		})
	}
}

func TestTypedValidatesBeforeCallingHandler(t *testing.T) {
	called := false
	h := typedRouter(t, func(r *web.Router) {
		web.Put(r, "/users/{id}", func(context.Context, updateUser) (struct{}, error) {
			called = true
			return struct{}{}, nil
		})
	})
	rec := request(h, http.MethodPut, "/users/1", `{"name":"","email":"nope"}`)
	if rec.Code != http.StatusUnprocessableEntity || called {
		t.Fatalf("status = %d, handler called = %v; want 422 without calling the handler", rec.Code, called)
	}
	want := validation.Errors{{Field: "name", Message: "is required"}, {Field: "email", Message: "must be a valid email address"}}
	if p := decodeProblem(t, rec); !slices.Equal(p.Errors, want) {
		t.Fatalf("errors = %v, want %v", p.Errors, want)
	}
}

func TestTypedAllowUnknownFields(t *testing.T) {
	type note struct {
		Text string `json:"text"`
	}
	h := typedRouter(t, func(r *web.Router) { web.Post(r, "/notes", echo[note], web.AllowUnknownFields()) })
	if rec := request(h, http.MethodPost, "/notes", `{"text":"hi","extra":1}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body)
	}
}

func TestTypedHandlerErrorsUseTheAdapter(t *testing.T) {
	type ref struct {
		ID int64 `path:"id"`
	}
	h := typedRouter(t, func(r *web.Router) {
		web.Get(r, "/users/{id}", func(context.Context, ref) (struct{}, error) {
			return struct{}{}, web.NewError(http.StatusNotFound, "user not found")
		})
	})
	rec := request(h, http.MethodGet, "/users/1", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Detail != "user not found" {
		t.Fatalf("status = %d, problem = %+v", rec.Code, p)
	}
}

type base struct {
	Tenant string `header:"x-tenant"`
}

type withEmbeddedParams struct {
	base
	Name string `json:"name"`
}

type mixedEmbedded struct {
	Meta
	ID int64 `path:"id"`
}

type Meta struct {
	Note string `json:"note"`
}

func TestTypedRegistrationErrors(t *testing.T) {
	type out struct{}
	tests := []struct {
		name     string
		register func(r *web.Router)
		want     string
	}{
		{"path field missing from route", func(r *web.Router) {
			web.Get(r, "/users/{userID}", echo[struct {
				ID int64 `path:"id"`
			}])
		}, "web: GET /users/{userID}: field ID: the route has no {id} wildcard"},
		{"unsupported param type", func(r *web.Router) {
			web.Get(r, "/tags", echo[struct {
				Tags []string `query:"tag"`
			}])
		}, "field Tags: unsupported type []string for query"},
		{"GET with body field", func(r *web.Router) {
			web.Get(r, "/search", echo[struct{ Term string }])
		}, "field Term: GET handlers cannot read a request body"},
		{"input not a struct", func(r *web.Router) { web.Post(r, "/n", echo[int]) }, "input type int must be a struct"},
		{"204 with output", func(r *web.Router) {
			web.Delete(r, "/x", func(context.Context, struct{}) (out, error) { return out{}, nil }, web.Status(http.StatusNoContent))
		}, "status 204 sends no body, so the output type must be struct{}"},
		{"non-2xx status", func(r *web.Router) { web.Post(r, "/x", echo[struct{}], web.Status(http.StatusFound)) }, "status 302 is not a 2xx success status"},
		{"two source tags", func(r *web.Router) {
			web.Get(r, "/x/{id}", echo[struct {
				ID int64 `path:"id" query:"id"`
			}])
		}, "field ID: use only one of the path, query and header tags"},
		{"empty tag name", func(r *web.Router) {
			web.Get(r, "/x", echo[struct {
				Q string `query:""`
			}])
		}, "field Q: query tag needs a name"},
		{"unexported tagged field", func(r *web.Router) {
			web.Get(r, "/x", echo[struct {
				q string `query:"q"`
			}])
		}, "field q: tagged fields must be exported"},
		{"embedded params", func(r *web.Router) { web.Post(r, "/x", echo[withEmbeddedParams]) }, "embedded field base: path, query and header tags work only on top-level fields"},
		{"embedded body with params", func(r *web.Router) { web.Put(r, "/x/{id}", echo[mixedEmbedded]) }, "embedded field Meta: not supported when the input also has path, query or header fields"},
		{"nil handler", func(r *web.Router) { web.Post[struct{}, out](r, "/x", nil) }, "nil handler"},
		{"nil option", func(r *web.Router) { web.Post(r, "/x", echo[struct{}], nil) }, "nil option"},
		{"non-positive body limit", func(r *web.Router) { web.Post(r, "/x", echo[struct{}], web.RouteBodyLimit(0)) }, "RouteBodyLimit 0 must be positive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newRouter()
			tt.register(r)
			_, err := r.Handler()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Handler error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}
