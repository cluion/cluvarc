// Package logging builds log/slog loggers that add context fields and redact sensitive values.
package logging

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
)

// Option configures New.
type Option func(*options)

type options struct {
	json   bool
	level  slog.Leveler
	redact []string
}

// JSON writes records as JSON instead of text.
func JSON() Option { return func(o *options) { o.json = true } }

// Level sets the minimum level, slog.LevelInfo by default.
func Level(l slog.Leveler) Option { return func(o *options) { o.level = l } }

// Redact adds key fragments to the default sensitive keys.
func Redact(fragments ...string) Option {
	return func(o *options) { o.redact = append(o.redact, fragments...) }
}

// defaultRedact lists the key fragments whose values are always redacted; matching ignores case.
var defaultRedact = []string{"password", "passwd", "secret", "token", "authorization", "cookie", "api_key", "apikey", "private_key", "credential", "dsn"}

const redacted = "[REDACTED]"

// New returns a logger that writes text to w, adds the fields from With and redacts sensitive values.
func New(w io.Writer, opts ...Option) *slog.Logger {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	ho := &slog.HandlerOptions{Level: o.level}
	var h slog.Handler
	if o.json {
		h = slog.NewJSONHandler(w, ho)
	} else {
		h = slog.NewTextHandler(w, ho)
	}
	return slog.New(NewHandler(h, o.redact...))
}

// NewHandler wraps next so that it adds the fields from With and redacts values whose key contains a sensitive fragment.
// The default fragments are password, passwd, secret, token, authorization, cookie, api_key, apikey, private_key, credential and dsn, and redact adds more.
// Matching ignores case.
func NewHandler(next slog.Handler, redact ...string) slog.Handler {
	keys := slices.Clone(defaultRedact)
	for _, k := range redact {
		// An empty fragment would match every key.
		if k != "" {
			keys = append(keys, strings.ToLower(k))
		}
	}
	return &handler{next: next, keys: keys}
}

type ctxKey struct{}

// With returns a context whose log calls include attrs, such as a request ID.
func With(ctx context.Context, attrs ...slog.Attr) context.Context {
	prev, _ := ctx.Value(ctxKey{}).([]slog.Attr)
	return context.WithValue(ctx, ctxKey{}, append(slices.Clip(prev), attrs...))
}

type handler struct {
	next slog.Handler
	keys []string
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.redact(a))
		return true
	})
	if attrs, ok := ctx.Value(ctxKey{}).([]slog.Attr); ok {
		for _, a := range attrs {
			out.AddAttrs(h.redact(a))
		}
	}
	return h.next.Handle(ctx, out)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = h.redact(a)
	}
	return &handler{next: h.next.WithAttrs(clean), keys: h.keys}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{next: h.next.WithGroup(name), keys: h.keys}
}

// redact replaces sensitive values, looking inside groups and values that implement slog.LogValuer.
func (h *handler) redact(a slog.Attr) slog.Attr {
	if h.sensitive(a.Key) {
		return slog.String(a.Key, redacted)
	}
	a.Value = a.Value.Resolve()
	if a.Value.Kind() != slog.KindGroup {
		return a
	}
	group := a.Value.Group()
	clean := make([]slog.Attr, len(group))
	for i, g := range group {
		clean[i] = h.redact(g)
	}
	return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}
}

func (h *handler) sensitive(key string) bool {
	key = strings.ToLower(key)
	return slices.ContainsFunc(h.keys, func(k string) bool { return strings.Contains(key, k) })
}
