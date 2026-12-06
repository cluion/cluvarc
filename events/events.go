// Package events delivers typed events to listeners registered in bootstrap.
// Publish runs the listeners synchronously in the caller's goroutine, with the caller's ctx.
// Inside a transaction, listeners that write through the same database.DB take part in it and are undone with it; other side effects, such as mail, are not.
// So publish after the commit when listeners act outside the database, such as in database.DB's AfterCommit.
// Once the data is committed, log Publish's error instead of returning it: returned from a queue job, it would run the job, and repeat its work, again.
package events

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
)

// Bus holds the listeners for each event type; it is safe for concurrent use.
// Create it with NewBus; the zero value is not usable.
type Bus struct {
	mu        sync.RWMutex
	listeners map[reflect.Type][]listener
}

type listener struct {
	name string
	call func(context.Context, any) error
}

// NewBus creates an empty bus.
func NewBus() *Bus {
	return &Bus{listeners: make(map[reflect.Type][]listener)}
}

// Listen registers fn for events of type E; listeners of one type run in registration order.
// It panics if fn is nil, since that is a wiring mistake in bootstrap.
func Listen[E any](b *Bus, fn func(context.Context, E) error) {
	if fn == nil {
		panic("events: Listen with a nil listener")
	}
	l := listener{
		name: runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name(),
		call: func(ctx context.Context, e any) error { return fn(ctx, e.(E)) },
	}
	t := reflect.TypeFor[E]()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listeners[t] = append(b.listeners[t], l)
}

// Publish calls every listener of E in order and returns their errors joined.
// Events match by their static type E; a listener that fails or panics does not stop the others.
func Publish[E any](ctx context.Context, b *Bus, e E) error {
	t := reflect.TypeFor[E]()
	b.mu.RLock()
	ls := slices.Clone(b.listeners[t])
	b.mu.RUnlock()
	var errs []error
	for _, l := range ls {
		if err := call(ctx, l, e); err != nil {
			errs = append(errs, fmt.Errorf("events: %s: listener %s: %w", t, l.name, err))
		}
	}
	return errors.Join(errs...)
}

func call(ctx context.Context, l listener, e any) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return l.call(ctx, e)
}
