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
