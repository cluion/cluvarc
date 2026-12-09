// Package web provides the HTTP layer: a router with groups and middleware, native and typed handlers, unified error responses, static files and the HTTP server module.
//
// # Typed handlers
//
// Get, Post, Put, Patch and Delete register a func(context.Context, In) (Out, error), where In is a struct.
// Fields tagged path, query or header are filled from the route wildcard, the query parameter or the request header of that name.
// Fields tagged form come from an application/x-www-form-urlencoded or multipart/form-data body, whose other content, such as unknown fields and files, is ignored; another body gets 415.
// Only Post, Put and Patch handlers have form fields, since net/http reads a form body only for those methods.
// Without form tags, other exported fields come from the JSON body; GET handlers, and an In without such fields, read no body and ignore one that is sent.
// A field tagged path, query, header or form is read only from there; a json tag on it applies only when the struct is written as JSON.
// So an In with form fields takes no JSON body, even if every field also has a json tag: a JSON client needs a route of its own.
// A body that is not application/json gets 415, and one larger than the limit gets 413; see BodyLimit, Router.BodyLimit and RouteBodyLimit.
// Invalid JSON, duplicate or unknown members and values of the wrong type get 400; AllowUnknownFields accepts unknown members.
// A parameter that does not parse, is repeated or is not valid UTF-8 gets 400 too.
// As browsers send them, an empty value leaves a field that is not a string at its zero value, and a bool field takes on as true.
// If In or *In has a Validate() error method, it runs after binding, and returning validation.Errors from it gets 422 with the field errors.
// Path, query, header and form tags work only on fields of In itself, not of a struct it embeds.
// An embedded struct may hold JSON body fields, so POST /notes and PUT /notes/{id} can share them; next to path, query or header fields, an unexported embedded type must be a struct embedded by value.
// Router.Handler reports a typed route with such an In, so the app does not start; Bind returns the error on every request, which answers 500.
// Out is written as JSON with 200, or with the status that Status sets; with 204, Out must be struct{}.
// If Out or *Out has a SetHeader(http.Header) method, it runs before the status is written, so Out can set headers such as Location or ETag.
// An error the handler returns goes to the same error adapter as the errors of native handlers.
// Bind gives native handlers the same binding, such as for a form whose handler renders HTML.
// A native handler also reads uploaded files and chooses the status per request, such as 200 for a replayed request whose first answer was 201; a typed handler does neither.
//
// # Errors
//
// A returned error becomes the response: validation.Errors gets 422 with the field errors, *Error its own status, detail and headers, an *http.MaxBytesError 413, and any other error 500 with no detail.
// An error from reading the request body, returned as it is, gets 408 when the server's read deadline passed and 400 otherwise, such as when the client sent less than it announced.
// By default errors are written as RFC 9457 application/problem+json; RenderErrors replaces that, such as with HTML error pages.
package web

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
)

// Handler handles a request; a returned error goes to the unified error adapter, which writes the error response.
// An error returned after the handler has started the response can no longer be sent: it is logged and the connection is closed, so the client sees an incomplete response rather than a complete-looking one.
type Handler func(w http.ResponseWriter, r *http.Request) error

// Middleware wraps a handler; it can act before and after the next handler and sees the error it returns.
type Middleware func(next Handler) Handler

// Error is an HTTP error; Detail is shown to clients, while Err is the internal cause that is never sent.
// The cause is logged at error level for a 5xx status and at debug level otherwise.
// Header holds headers to send with the error, such as Retry-After on a 429 or WWW-Authenticate on a 401; each replaces a header of the same name that the handler set.
type Error struct {
	Status int
	Detail string
	Err    error
	Header http.Header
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
