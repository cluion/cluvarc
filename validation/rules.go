package validation

import (
	"cmp"
	"errors"
	"fmt"
	"net/mail"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Required rejects the zero value, such as 0, and a string that is empty or only spaces, such as "   ".
func Required[T comparable](v T) error {
	var zero T
	if v == zero {
		return errors.New("is required")
	}
	// reflect also catches string types of the app's own, such as type Status string.
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.String && strings.TrimSpace(rv.String()) == "" {
		return errors.New("is required")
	}
	return nil
}

// MinLen rejects strings with fewer than n characters.
func MinLen(n int) Rule[string] {
	return func(v string) error {
		if utf8.RuneCountInString(v) < n {
			return fmt.Errorf("must be at least %d characters", n)
		}
		return nil
	}
}

// MaxLen rejects strings with more than n characters.
func MaxLen(n int) Rule[string] {
	return func(v string) error {
		if utf8.RuneCountInString(v) > n {
			return fmt.Errorf("must be at most %d characters", n)
		}
		return nil
	}
}

// Min rejects values less than limit.
func Min[T cmp.Ordered](limit T) Rule[T] {
	return func(v T) error {
		if v < limit {
			return fmt.Errorf("must be at least %v", limit)
		}
		return nil
	}
}

// Max rejects values greater than limit.
func Max[T cmp.Ordered](limit T) Rule[T] {
	return func(v T) error {
		if v > limit {
			return fmt.Errorf("must be at most %v", limit)
		}
		return nil
	}
}

// OneOf rejects values that are not in allowed.
func OneOf[T comparable](allowed ...T) Rule[T] {
	names := make([]string, len(allowed))
	for i, a := range allowed {
		names[i] = fmt.Sprint(a)
		if names[i] == "" {
			names[i] = `""`
		}
	}
	msg := "must be one of: " + strings.Join(names, ", ")
	return func(v T) error {
		for _, a := range allowed {
			if v == a {
				return nil
			}
		}
		return errors.New(msg)
	}
}

// Email rejects strings that are not a bare email address such as "ada@example.com".
// An empty string is accepted, so combine it with Required when the field must be present.
func Email(v string) error {
	if v == "" {
		return nil
	}
	addr, err := mail.ParseAddress(v)
	if err != nil || addr.Address != v {
		return errors.New("must be a valid email address")
	}
	return nil
}
