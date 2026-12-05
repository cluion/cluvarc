// Package web provides the HTTP layer: a router with groups and middleware, native and typed handlers, unified error responses, static files and the HTTP server module.
package web

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
)

// Handler handles a request; a returned error goes to the unified error adapter, which writes the error response.
type Handler func(w http.ResponseWriter, r *http.Request) error

// Middleware wraps a handler; it can act before and after the next handler and sees the error it returns.
type Middleware func(next Handler) Handler

// Error is an HTTP error; Detail is shown to clients, while Err is the internal cause that is logged but never sent.
type Error struct {
	Status int
	Detail string
	Err    error
}

// NewError returns an Error with the given status and a detail that is safe to show to clients.
func NewError(status int, detail string) *Error {
	return &Error{Status: status, Detail: detail}
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("web: %d %s", e.Status, http.StatusText(e.Status))
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// JSON writes v as JSON with the given status.
// It encodes v before writing anything, so an encoding error leaves the response untouched for the error adapter.
func JSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("web: encode response: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("web: write response: %w", err)
	}
	return nil
}
