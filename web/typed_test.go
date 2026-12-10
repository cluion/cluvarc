package web_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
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
		web.Get(r, "/events", echo[struct {
			From time.Time `query:"from"`
		}])
		web.Post(r, "/events", echo[struct {
			At time.Time `json:"at"`
		}])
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
		{"null", "PUT", "/users/1", "application/json", `null`, 400, "request body must be a JSON object"},
		{"trailing data", "PUT", "/users/1", "application/json", `{"name":"Ada"} {}`, 400, "request body is not valid JSON"},
		{"duplicate member", "PUT", "/users/1", "application/json", `{"name":"Ada","name":"Bob"}`, 400, `duplicate field "name"`},
		{"JSON time without RFC 3339", "POST", "/events", "application/json", `{"at":"2026-12-10T09:00:00"}`, 400, `field "at" has the wrong type; use RFC 3339, such as 2026-12-10T09:00:00Z`},
		{"too large", "PUT", "/users/1", "application/json", `{"name":"` + strings.Repeat("a", 100) + `"}`, 413, "request body is too large"},
		{"invalid path value", "PUT", "/users/abc", "application/json", `{"name":"Ada"}`, 400, `invalid path parameter "id"`},
		{"invalid query value", "GET", "/pages?page=x", "", ``, 400, `invalid query parameter "page"`},
		{"time without RFC 3339", "GET", "/events?from=2026-12-10", "", ``, 400, `invalid query parameter "from"; use RFC 3339, such as 2026-12-10T09:00:00Z`},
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

// noteFields are the body fields that creating and updating a note share; its Validate method runs for both.
type noteFields struct {
	Title string `json:"title"`
	Meta
}

func (f noteFields) Validate() error {
	return validation.Check(validation.Field("title", f.Title, validation.Required))
}

type updateNote struct {
	ID int64 `path:"id"`
	noteFields
}

func TestTypedBindsEmbeddedBodyFields(t *testing.T) {
	h := typedRouter(t, func(r *web.Router) {
		web.Post(r, "/notes", echo[noteFields])
		web.Put(r, "/notes/{id}", echo[updateNote])
		web.Put(r, "/meta/{id}", echo[mixedEmbedded])
		web.Put(r, "/meta-pointer/{id}", echo[struct {
			*Meta
			ID int64 `path:"id"`
		}])
	})
	for _, tt := range []struct {
		method, target, body string
		wantStatus           int
		want                 string
	}{
		{"POST", "/notes", `{"title":"a","note":"b"}`, 200, `{"title":"a","note":"b"}`},
		{"PUT", "/notes/7", `{"title":"a","note":"b"}`, 200, `{"ID":7,"title":"a","note":"b"}`},
		{"PUT", "/meta/7", `{"note":"b"}`, 200, `{"note":"b","ID":7}`},
		{"PUT", "/meta-pointer/7", `{"note":"b"}`, 200, `{"note":"b","ID":7}`},
		{"PUT", "/notes/7", `{"title":"a","ID":2}`, 400, `unknown field \"ID\"`},
		{"PUT", "/notes/7", `{"title":" "}`, 422, "title"},
	} {
		rec := request(h, tt.method, tt.target, tt.body)
		if rec.Code != tt.wantStatus || !strings.Contains(rec.Body.String(), tt.want) {
			t.Errorf("%s %s %s = %d %s; want %d with %s", tt.method, tt.target, tt.body, rec.Code, rec.Body, tt.wantStatus, tt.want)
		}
	}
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
		}, "field ID: use only one of the path, query, header and form tags"},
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
		{"embedded params", func(r *web.Router) { web.Post(r, "/x", echo[withEmbeddedParams]) }, "embedded field base: path, query, header and form tags work only on top-level fields"},
		{"embedded pointer to an unexported type with params", func(r *web.Router) {
			web.Put(r, "/x/{id}", echo[struct {
				*noteFields
				ID int64 `path:"id"`
			}])
		}, "embedded field noteFields: an unexported type must be a struct embedded by value"},
		{"embedded type that unmarshals itself with params", func(r *web.Router) {
			web.Put(r, "/x/{id}", echo[struct {
				time.Time
				ID int64 `path:"id"`
			}])
		}, "must not implement marshal or unmarshal methods"},
		{"form with JSON body field", func(r *web.Router) {
			web.Post(r, "/x", echo[struct {
				Title string `form:"title"`
				Body  string
			}])
		}, "field Body: an input with form fields reads no JSON body"},
		{"GET with form field", func(r *web.Router) {
			web.Get(r, "/x", echo[struct {
				Title string `form:"title"`
			}])
		}, "GET handlers have no form fields, since a form body is read only for POST, PUT and PATCH"},
		{"DELETE with form field", func(r *web.Router) {
			web.Delete(r, "/x", echo[struct {
				Reason string `form:"reason"`
			}])
		}, "DELETE handlers have no form fields"},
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

type postForm struct {
	ID    int64  `path:"id"`
	Title string `form:"title"`
	Draft bool   `form:"draft"`
}

func (in postForm) Validate() error {
	return validation.Check(validation.Field("title", in.Title, validation.Required))
}

func TestTypedBindsForms(t *testing.T) {
	h := typedRouter(t, func(r *web.Router) {
		web.Post(r, "/posts/{id}", echo[postForm], web.RouteBodyLimit(64))
	})
	post := func(ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/posts/7", strings.NewReader(body))
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	const urlencoded = "application/x-www-form-urlencoded"
	multipart := "multipart/form-data; boundary=b"
	tests := []struct {
		name, ct, body string
		code           int
		want           string
	}{
		{"urlencoded", urlencoded, "title=Hello+world&draft=true&submit=Save", 200, `{"ID":7,"Title":"Hello world","Draft":true}`},
		{"multipart", multipart, "--b\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nHi\r\n--b--\r\n", 200, `{"ID":7,"Title":"Hi","Draft":false}`},
		{"validated", urlencoded, "draft=true", 422, `"field":"title"`},
		{"repeated", urlencoded, "title=a&title=b", 400, `form field \"title\" must not be repeated`},
		{"bad value", urlencoded, "title=a&draft=maybe", 400, `invalid form field \"draft\"`},
		{"checkbox", urlencoded, "title=a&draft=on", 200, `"Draft":true`},
		{"empty value", urlencoded, "title=a&draft=", 200, `"Draft":false`},
		{"JSON body", "application/json", `{"title":"x"}`, 415, "request body must be a form"},
		{"too large", urlencoded, "title=" + strings.Repeat("x", 100), 413, "request body is too large"},
		{"broken multipart", multipart, "--b\r\nno headers", 400, "request body is not a valid form"},
	}
	for _, tt := range tests {
		rec := post(tt.ct, tt.body)
		if rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.want) {
			t.Errorf("%s: %d %s, want %d containing %s", tt.name, rec.Code, rec.Body, tt.code, tt.want)
		}
	}
}

func TestBindInNativeHandler(t *testing.T) {
	r, _ := newRouter()
	r.Post("/posts/{id}", func(w http.ResponseWriter, req *http.Request) error {
		in, err := web.Bind[postForm](req)
		var verrs validation.Errors
		if errors.As(err, &verrs) {
			// A form page renders its errors next to the inputs instead of returning them.
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, err = w.Write([]byte("title: " + verrs.Map()["title"]))
			return err
		}
		if err != nil {
			return err
		}
		return web.JSON(w, http.StatusOK, in)
	})
	r.Post("/broken", func(w http.ResponseWriter, req *http.Request) error {
		_, err := web.Bind[postForm](req)
		return err
	})
	h := mustHandler(t, r)
	form := func(target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := form("/posts/3", "title=Hi"); rec.Code != 200 || rec.Body.String() != `{"ID":3,"Title":"Hi","Draft":false}` {
		t.Errorf("bound = %d %s", rec.Code, rec.Body)
	}
	if rec := form("/posts/3", "title="); rec.Code != 422 || rec.Body.String() != "title: is required" {
		t.Errorf("invalid = %d %s", rec.Code, rec.Body)
	}
	if rec := form("/posts/3", "%zz"); rec.Code != 400 {
		t.Errorf("malformed = %d %s, want 400", rec.Code, rec.Body)
	}
	// The input names a wildcard that this route does not have: a mistake in the code, so 500.
	if rec := form("/broken", "title=Hi"); rec.Code != 500 {
		t.Errorf("mismatched input = %d %s, want 500", rec.Code, rec.Body)
	}
}

// r.FormFile fails for a request that is not a multipart form or lacks the file; that is the client's mistake, not a server error.
func TestFormFileErrorsAreClientErrors(t *testing.T) {
	r, _ := newRouter()
	r.Post("/upload", func(w http.ResponseWriter, req *http.Request) error {
		_, _, err := req.FormFile("file")
		return err
	})
	h := mustHandler(t, r)
	for _, tt := range []struct {
		contentType, body string
		status            int
		detail            string
	}{
		{"application/x-www-form-urlencoded", "note=hi", 415, "request body must be a multipart form"},
		{"multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"note\"\r\n\r\nhi\r\n--b--\r\n", 400, "the form is missing a file"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(tt.body))
		req.Header.Set("Content-Type", tt.contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if p := decodeProblem(t, rec); rec.Code != tt.status || p.Detail != tt.detail {
			t.Errorf("%s: %d %q, want %d %q", tt.contentType, rec.Code, p.Detail, tt.status, tt.detail)
		}
	}
}

// A file name that is not UTF-8 would make the JSON response, and later ones that list the file, fail.
func TestBindFixesFileNames(t *testing.T) {
	r, _ := newRouter()
	r.Post("/posts/{id}", func(w http.ResponseWriter, req *http.Request) error {
		if _, err := web.Bind[postForm](req); err != nil {
			return err
		}
		_, hdr, err := req.FormFile("file")
		if err != nil {
			return err
		}
		return web.JSON(w, http.StatusCreated, map[string]string{"name": hdr.Filename})
	})
	req := httptest.NewRequest(http.MethodPost, "/posts/3", strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nHi\r\n--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"bad\xff.txt\"\r\n\r\ndata\r\n--b--\r\n"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	rec := httptest.NewRecorder()
	mustHandler(t, r).ServeHTTP(rec, req)
	if rec.Code != 201 || rec.Body.String() != "{\"name\":\"bad\uFFFD.txt\"}" {
		t.Errorf("upload = %d %s, want 201 with the name's invalid byte replaced", rec.Code, rec.Body)
	}
}

type created struct {
	ID int64 `json:"id"`
}

func (c created) SetHeader(h http.Header) { h.Set("Location", "/items/"+strconv.FormatInt(c.ID, 10)) }

type versioned struct {
	Version int `json:"version"`
}

func (v *versioned) SetHeader(h http.Header) { h.Set("ETag", `"`+strconv.Itoa(v.Version)+`"`) }

func TestTypedOutputSetsHeaders(t *testing.T) {
	h := typedRouter(t, func(r *web.Router) {
		web.Post(r, "/items", func(context.Context, struct{}) (created, error) { return created{ID: 5}, nil }, web.Status(http.StatusCreated))
		web.Get(r, "/doc", func(context.Context, struct{}) (*versioned, error) { return &versioned{Version: 3}, nil })
	})
	rec := request(h, http.MethodPost, "/items", "{}")
	if rec.Code != http.StatusCreated || rec.Header().Get("Location") != "/items/5" || rec.Body.String() != `{"id":5}` {
		t.Fatalf("POST /items = %d %s with Location %q", rec.Code, rec.Body, rec.Header().Get("Location"))
	}
	rec = request(h, http.MethodGet, "/doc", "")
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != `"3"` {
		t.Fatalf("GET /doc = %d with ETag %q, want the pointer output's header", rec.Code, rec.Header().Get("ETag"))
	}
}

func TestMultipartUploadLeavesNoTemporaryFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	type upload struct {
		Title string `form:"title"`
	}
	const size = 2 << 20
	r := web.NewRouter(slog.New(slog.DiscardHandler), web.BodyLimit(4<<20))
	web.Post(r, "/typed", func(context.Context, upload) (upload, error) { return upload{}, nil }, web.RouteBodyLimit(4<<20))
	// Bind keeps a file this large in a temporary file rather than in memory.
	readFile := func(w http.ResponseWriter, req *http.Request) error {
		if left, _ := os.ReadDir(tmp); len(left) == 0 {
			return errors.New("the uploaded file is not in a temporary file")
		}
		f, _, err := req.FormFile("file")
		if err != nil {
			return err
		}
		defer f.Close()
		n, err := io.Copy(io.Discard, f)
		if err != nil {
			return err
		}
		return web.JSON(w, http.StatusOK, n)
	}
	r.Post("/native", func(w http.ResponseWriter, req *http.Request) error {
		if _, err := web.Bind[upload](req); err != nil {
			return err
		}
		return readFile(w, req)
	})
	// A handler that parses the form itself, as r.FormFile alone does, gets its temporary files removed as well.
	r.Post("/parsed", func(w http.ResponseWriter, req *http.Request) error {
		if err := req.ParseMultipartForm(1 << 10); err != nil {
			return err
		}
		return readFile(w, req)
	})
	h := mustHandler(t, r)
	body := "--b\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nHi\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.bin\"\r\n\r\n" + strings.Repeat("x", size) + "\r\n--b--\r\n"
	for _, path := range []string{"/typed", "/native", "/parsed"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || path != "/typed" && rec.Body.String() != strconv.Itoa(size) {
			t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	// A recorder never cleans up, so any temporary file would still be here.
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}
