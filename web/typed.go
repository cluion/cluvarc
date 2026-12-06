package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
)

// DefaultBodyLimit is the default request body limit for every route, 1 MiB.
const DefaultBodyLimit = 1 << 20

// TypedOption configures a typed handler.
type TypedOption func(*typedConfig)

type typedConfig struct {
	status       int
	maxBody      int64
	allowUnknown bool
}

// Status sets the success status, 200 by default; 204 sends no body and requires struct{} as the output type.
func Status(code int) TypedOption {
	return func(c *typedConfig) { c.status = code }
}

// RouteBodyLimit sets this route's request body limit in bytes, overriding the router's and the group's BodyLimit; larger bodies get 413.
func RouteBodyLimit(n int64) TypedOption {
	return func(c *typedConfig) { c.maxBody = n }
}

// AllowUnknownFields accepts JSON members that In does not declare; by default they are rejected with 400.
func AllowUnknownFields() TypedOption {
	return func(c *typedConfig) { c.allowUnknown = true }
}

type validator interface {
	Validate() error
}

type headerSetter interface {
	SetHeader(h http.Header)
}

// Get registers a typed handler for GET, which also answers HEAD.
// In is bound from path, query and header tags only, as GET handlers read no body; the package documentation has the details.
func Get[In, Out any](r *Router, path string, fn func(context.Context, In) (Out, error), opts ...TypedOption) {
	typed(r, http.MethodGet, path, fn, opts)
}

// Post registers a typed handler for POST; the package documentation describes how In is bound and Out is written.
func Post[In, Out any](r *Router, path string, fn func(context.Context, In) (Out, error), opts ...TypedOption) {
	typed(r, http.MethodPost, path, fn, opts)
}

// Put registers a typed handler for PUT; the package documentation describes how In is bound and Out is written.
func Put[In, Out any](r *Router, path string, fn func(context.Context, In) (Out, error), opts ...TypedOption) {
	typed(r, http.MethodPut, path, fn, opts)
}

// Patch registers a typed handler for PATCH; the package documentation describes how In is bound and Out is written.
func Patch[In, Out any](r *Router, path string, fn func(context.Context, In) (Out, error), opts ...TypedOption) {
	typed(r, http.MethodPatch, path, fn, opts)
}

// Delete registers a typed handler for DELETE; the package documentation describes how In is bound and Out is written.
func Delete[In, Out any](r *Router, path string, fn func(context.Context, In) (Out, error), opts ...TypedOption) {
	typed(r, http.MethodDelete, path, fn, opts)
}

func typed[In, Out any](r *Router, method, path string, fn func(context.Context, In) (Out, error), opts []TypedOption) {
	r.add(method, path, func(full string) (Handler, int64, error) {
		return newTyped(method, full, fn, opts, r.bodyLimit())
	})
}

// newTyped analyzes In once at registration and returns the handler that binds, validates, calls fn and writes Out.
// Fields tagged path, query, header or form come from those sources; other exported fields come from the JSON body.
// If In or *In has a Validate() error method, it runs after binding; return validation.Errors from it to get 422.
// It also returns the route's body limit.
func newTyped[In, Out any](method, path string, fn func(context.Context, In) (Out, error), opts []TypedOption, maxBody int64) (Handler, int64, error) {
	if fn == nil {
		return nil, 0, errors.New("nil handler")
	}
	cfg := typedConfig{status: http.StatusOK, maxBody: maxBody}
	for _, opt := range opts {
		if opt == nil {
			return nil, 0, errors.New("nil option")
		}
		opt(&cfg)
	}
	if cfg.status < 200 || cfg.status > 299 {
		return nil, 0, fmt.Errorf("status %d is not a 2xx success status", cfg.status)
	}
	if cfg.maxBody <= 0 {
		return nil, 0, fmt.Errorf("RouteBodyLimit %d must be positive", cfg.maxBody)
	}
	noBody := cfg.status == http.StatusNoContent
	if noBody && reflect.TypeFor[Out]() != reflect.TypeFor[struct{}]() {
		return nil, 0, fmt.Errorf("status 204 sends no body, so the output type must be struct{}, not %s", reflect.TypeFor[Out]())
	}
	b, err := newBinder(reflect.TypeFor[In](), method, path)
	if err != nil {
		return nil, 0, err
	}
	_, validates := any((*In)(nil)).(validator)
	_, setsHeader := any((*Out)(nil)).(headerSetter)
	// When Out is itself a pointer, its own method set has the method.
	_, ptrSetsHeader := any(*new(Out)).(headerSetter)
	return func(w http.ResponseWriter, r *http.Request) error {
		defer removeFormFiles(r)
		var in In
		if err := b.bind(w, r, reflect.ValueOf(&in).Elem(), &cfg); err != nil {
			return err
		}
		if validates {
			if err := any(&in).(validator).Validate(); err != nil {
				return err
			}
		}
		out, err := fn(r.Context(), in)
		if err != nil {
			return err
		}
		switch {
		case setsHeader:
			any(&out).(headerSetter).SetHeader(w.Header())
		case ptrSetsHeader:
			any(out).(headerSetter).SetHeader(w.Header())
		}
		if noBody {
			w.WriteHeader(cfg.status)
			return nil
		}
		return JSON(w, cfg.status, out)
	}, cfg.maxBody, nil
}
