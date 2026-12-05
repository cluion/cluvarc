package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"go.cluion.com/cluvarc/logging"
)

// credentials is a LogValuer whose resolved group holds a secret.
type credentials struct{ user, password string }

func (c credentials) LogValue() slog.Value {
	return slog.GroupValue(slog.String("user", c.user), slog.String("password", c.password))
}

func TestRedactsAndAddsContextFields(t *testing.T) {
	var buf bytes.Buffer
	log := logging.New(&buf, logging.Options{Format: logging.JSON, Redact: []string{"card_number"}}).
		With("API_KEY", "s3cr3t", "service", "api")
	ctx := logging.With(context.Background(), slog.String("request_id", "r-1"), slog.String("session_token", "s3cr3t"))
	log.InfoContext(ctx, "login",
		"user", "ada",
		"Password", "s3cr3t",
		slog.Group("db", slog.String("host", "127.0.0.1"), slog.String("dsn", "postgres://u:s3cr3t@h/db")),
		"login", credentials{user: "ada", password: "s3cr3t"},
		"card_number", "s3cr3t",
	)
	if strings.Contains(buf.String(), "s3cr3t") {
		t.Fatalf("log leaks a secret: %s", buf.String())
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"service":       "api",
		"API_KEY":       "[REDACTED]",
		"user":          "ada",
		"Password":      "[REDACTED]",
		"db":            map[string]any{"host": "127.0.0.1", "dsn": "[REDACTED]"},
		"login":         map[string]any{"user": "ada", "password": "[REDACTED]"},
		"card_number":   "[REDACTED]",
		"request_id":    "r-1",
		"session_token": "[REDACTED]",
	}
	for k, v := range want {
		if g, _ := json.Marshal(got[k]); string(g) != mustJSON(t, v) {
			t.Errorf("%s = %s, want %s", k, g, mustJSON(t, v))
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWithKeepsEarlierFields(t *testing.T) {
	var buf bytes.Buffer
	log := logging.New(&buf, logging.Options{})
	base := logging.With(context.Background(), slog.String("request_id", "r-1"))
	a := logging.With(base, slog.String("step", "a"))
	_ = logging.With(base, slog.String("step", "b"))
	log.InfoContext(a, "done")
	if got := buf.String(); !strings.Contains(got, "request_id=r-1 step=a") || strings.Contains(got, "step=b") {
		t.Fatalf("text log = %q", got)
	}
}

func TestLevel(t *testing.T) {
	var buf bytes.Buffer
	log := logging.New(&buf, logging.Options{Level: slog.LevelWarn})
	log.Info("hidden")
	log.Warn("shown")
	if got := buf.String(); strings.Contains(got, "hidden") || !strings.Contains(got, "shown") {
		t.Fatalf("log = %q", got)
	}
}
