package config

import (
	"encoding/json"
	"log/slog"
)

const redacted = "[REDACTED]"

// Secret is a sensitive configuration value, such as a password or a database URL with credentials.
// It loads like a string, but fmt, slog and JSON show it as [REDACTED]; Reveal returns the value.
// An empty Secret prints as empty, so a missing value is still visible.
type Secret string

// Reveal returns the actual value; pass it only to the code that needs it.
func (s Secret) Reveal() string { return string(s) }

func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return redacted
}

// GoString keeps %#v from printing the value.
func (s Secret) GoString() string { return `config.Secret("` + s.String() + `")` }

func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }
