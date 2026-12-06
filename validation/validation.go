// Package validation checks typed input with composable rules and reports field errors that are safe to show to clients.
//
// A rule has the type of the field it checks.
// Min, Max and OneOf take it from their arguments, and an untyped constant such as 1 makes them int rules, so other number types name theirs:
//
//	validation.Field("product_id", in.ProductID, validation.Min[int64](1))
package validation

import "strings"

// Rule checks a value and returns an error whose message is safe to show to clients, such as "is required".
type Rule[T any] func(v T) error

// FieldError reports why one field is invalid.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Errors lists invalid fields; web handlers respond to it with 422 Unprocessable Entity.
type Errors []FieldError

func (e Errors) Error() string {
	msgs := make([]string, len(e))
	for i, f := range e {
		msgs[i] = f.Field + " " + f.Message
	}
	return "validation: " + strings.Join(msgs, "; ")
}

// Map returns each field's first message, keyed by field name, for a form that shows one message next to each input.
func (e Errors) Map() map[string]string {
	m := make(map[string]string, len(e))
	for _, f := range e {
		if _, ok := m[f.Field]; !ok {
			m[f.Field] = f.Message
		}
	}
	return m
}

// Field checks v against rules in order, stops at the first failure, and returns nil when v is valid.
func Field[T any](name string, v T, rules ...Rule[T]) *FieldError {
	for _, rule := range rules {
		if err := rule(v); err != nil {
			return &FieldError{Field: name, Message: err.Error()}
		}
	}
	return nil
}

// Check returns the failed fields as Errors, or nil when every field is valid.
func Check(fields ...*FieldError) error {
	var errs Errors
	for _, f := range fields {
		if f != nil {
			errs = append(errs, *f)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}
