// Package config loads typed configuration structs; the caller chooses the sources and their order explicitly.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
)

// Source writes configuration into dst, which is a pointer to the configuration struct.
type Source func(dst any) error

// Load starts from defaults and applies sources in order, with later sources overriding earlier ones.
// If *T implements Validate() error, it is called after loading.
// Sources may modify maps and slices inside defaults, so pass a freshly built value each time.
func Load[T any](defaults T, sources ...Source) (T, error) {
	var zero T
	if t := reflect.TypeFor[T](); t.Kind() != reflect.Struct {
		return zero, fmt.Errorf("config: %s is not a struct", t)
	}
	cfg := defaults
	for _, src := range sources {
		if err := src(&cfg); err != nil {
			return zero, err
		}
	}
	if v, ok := any(&cfg).(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return zero, fmt.Errorf("config: %w", err)
		}
	}
	return cfg, nil
}

// JSONFile reads configuration from a JSON file; the file must exist, and unknown fields are errors.
func JSONFile(path string) Source {
	return func(dst any) error {
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("config: %w", err)
		}
		defer f.Close()
		dec := json.NewDecoder(f)
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst); err != nil {
			return fmt.Errorf("config: decode %s: %w", path, err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return fmt.Errorf("config: decode %s: unexpected data after top-level value", path)
		}
		return nil
	}
}

// Env reads fields tagged with env from lookup, which is usually os.LookupEnv.
// A tagged field takes a string, such as a Secret, a bool, integer, float, time.Duration or a type with an UnmarshalText method, such as time.Time:
//   - bools take what strconv.ParseBool takes, such as true, false, 1 and 0;
//   - integers are decimal, durations are as time.ParseDuration reads them, such as 1h30m, and a time.Time takes RFC 3339 only;
//   - a variable that is set but empty is a value: it empties a string and fails for the other types.
//
// Another type, such as []string, fails Load even when its variable is unset; give the field a type of your own with UnmarshalText, such as one that splits on commas.
// Untagged struct fields are read through, so a group of settings can be a struct of its own.
func Env(lookup func(key string) (string, bool)) Source {
	return func(dst any) error {
		return applyEnv(reflect.ValueOf(dst).Elem(), lookup)
	}
}

// DotEnv reads a .env file and applies it through env tags; it is meant for development and must be added explicitly.
func DotEnv(path string) Source {
	return func(dst any) error {
		vars, err := readDotEnv(path)
		if err != nil {
			return err
		}
		return applyEnv(reflect.ValueOf(dst).Elem(), func(key string) (string, bool) {
			v, ok := vars[key]
			return v, ok
		})
	}
}
