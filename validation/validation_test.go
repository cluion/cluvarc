package validation_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/cluion/cluvarc/validation"
)

// status is a string type of the app's own.
type status string

type signup struct {
	Name  string
	Email string
	Age   int
	Plan  string
}

func (s signup) Validate() error {
	return validation.Check(
		validation.Field("name", s.Name, validation.Required, validation.MinLen(2), validation.MaxLen(5)),
		validation.Field("email", s.Email, validation.Required, validation.Email),
		validation.Field("age", s.Age, validation.Min(18), validation.Max(130)),
		validation.Field("plan", s.Plan, validation.OneOf("free", "pro")),
	)
}

func TestCheckReportsEachInvalidFieldOnce(t *testing.T) {
	err := signup{Name: "", Email: "Ada <ada@example.com>", Age: 7, Plan: "gold"}.Validate()
	var got validation.Errors
	if !errors.As(err, &got) {
		t.Fatalf("error = %v, want validation.Errors", err)
	}
	// Name stops at Required, so MinLen is not reported for the same field.
	want := validation.Errors{
		{Field: "name", Message: "is required"},
		{Field: "email", Message: "must be a valid email address"},
		{Field: "age", Message: "must be at least 18"},
		{Field: "plan", Message: "must be one of: free, pro"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
}

func TestCheckReturnsNilWhenValid(t *testing.T) {
	if err := (signup{Name: "Ada", Email: "ada@example.com", Age: 36, Plan: "pro"}).Validate(); err != nil {
		t.Fatalf("Validate = %v, want nil", err)
	}
}

func TestRules(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"min length counts characters", validation.MinLen(3)("日本語"), ""},
		{"min length", validation.MinLen(3)("ab"), "must be at least 3 characters"},
		{"max length counts characters", validation.MaxLen(2)("日本"), ""},
		{"max length", validation.MaxLen(2)("abc"), "must be at most 2 characters"},
		{"max number", validation.Max(1.5)(2), "must be at most 1.5"},
		{"one of shows an empty value", validation.OneOf("", "admin")("x"), `must be one of: "", admin`},
		{"required zero int", validation.Required(0), "is required"},
		{"required blank string", validation.Required(" \t\u3000"), "is required"},
		{"required blank string type", validation.Required(status(" ")), "is required"},
		{"required text with spaces", validation.Required(" a "), ""},
		{"email accepts empty", validation.Email(""), ""},
		{"email rejects missing domain", validation.Email("ada"), "must be a valid email address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if tt.err != nil {
				got = tt.err.Error()
			}
			if got != tt.want {
				t.Fatalf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorsMessage(t *testing.T) {
	err := validation.Errors{{Field: "name", Message: "is required"}, {Field: "age", Message: "must be at least 18"}}
	if got, want := err.Error(), "validation: name is required; age must be at least 18"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
