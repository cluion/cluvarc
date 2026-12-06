// Package cache defines the cache contract, an in-memory store and the Remember helper.
package cache

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
)

// Store is a cache of byte values; the caller chooses the encoding, so stores stay interchangeable.
// A ttl of 0 means the value does not expire; a negative ttl is an error.
type Store interface {
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

var errEmptyKey = errors.New("cache: empty key")

// Remember returns the cached value for key, or calls fn and caches its result as JSON for ttl.
// The value is returned as JSON gives it back, after a miss as after a hit, so fields that JSON leaves out, such as unexported or json:"-" ones, are zero.
// A cached value that no longer decodes into T, such as after T changed, counts as a miss and is replaced.
// Concurrent misses of the same key and store in this process wait for one call of fn and share its result, as a hit would, or its error.
// When the caller running fn returns because its ctx ended, or fn panics, the waiting callers merge again, so one of them runs fn.
func Remember[T any](ctx context.Context, s Store, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	b, ok, err := s.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if ok {
		var v T
		if json.Unmarshal(b, &v) == nil {
			return v, nil
		}
	}
	// A store that cannot be a map key, which is rare, has its misses loaded separately.
	if !reflect.ValueOf(s).Comparable() {
		v, _, err := load(ctx, s, key, ttl, fn)
		return v, err
	}
	k := flightKey{s, key}
	flightsMu.Lock()
	if f, ok := flights[k]; ok {
		flightsMu.Unlock()
		return await(ctx, f, s, key, ttl, fn)
	}
	f := &flight{done: make(chan struct{})}
	flights[k] = f
	flightsMu.Unlock()
	defer func() {
		flightsMu.Lock()
		delete(flights, k)
		flightsMu.Unlock()
		close(f.done)
	}()
	// A caller that finished loading after this caller's Get, and so before this flight, has cached the value.
	b, ok, err = s.Get(ctx, key)
	var v T
	if err == nil && !(ok && json.Unmarshal(b, &v) == nil) {
		v, b, err = load(ctx, s, key, ttl, fn)
	}
	f.value, f.err, f.shared = b, err, ctx.Err() == nil
	return v, err
}

// flight is a call of a Remember loader that concurrent misses of its key wait for.
type flight struct {
	done   chan struct{}
	value  []byte // the encoded result, when err is nil
	err    error
	shared bool // false when the loading caller's ctx ended or fn panicked, so waiting callers try again
}

type flightKey struct {
	s   Store
	key string
}

var (
	flightsMu sync.Mutex
	flights   = make(map[flightKey]*flight)
)

// await waits for f and decodes its result; it tries again when the result is not shared, and runs fn itself when it does not decode into T.
func await[T any](ctx context.Context, f *flight, s Store, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	select {
	case <-f.done:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	if !f.shared {
		return Remember(ctx, s, key, ttl, fn)
	}
	if f.err != nil {
		return zero, f.err
	}
	var v T
	if json.Unmarshal(f.value, &v) == nil {
		return v, nil
	}
	v, _, err := load(ctx, s, key, ttl, fn)
	return v, err
}

// load calls fn and caches its result, which it returns with its encoding.
func load[T any](ctx context.Context, s Store, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, []byte, error) {
	var zero T
	v, err := fn(ctx)
	if err != nil {
		return zero, nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return zero, nil, fmt.Errorf("cache: encode %s: %w", key, err)
	}
	if err := s.Set(ctx, key, b, ttl); err != nil {
		return zero, nil, err
	}
	// The caller gets what a hit would give, so fields that JSON leaves out are zero for every caller.
	var cached T
	if json.Unmarshal(b, &cached) != nil {
		return v, b, nil
	}
	return cached, b, nil
}

// sweepInterval bounds how often Set scans for expired entries.
const sweepInterval = time.Minute

// Memory is an in-process Store; it copies values in and out, so callers cannot change what is cached.
// Create it with NewMemory; the zero value is not usable.
type Memory struct {
	mu        sync.Mutex
	items     map[string]item
	lastSweep time.Time
}

type item struct {
	value   []byte
	expires time.Time
}

func (it item) expired(now time.Time) bool {
	return !it.expires.IsZero() && !now.Before(it.expires)
}

// NewMemory creates an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{items: make(map[string]item), lastSweep: time.Now()}
}

// Get returns a copy of the value for key; ok is false when it is missing or expired.
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	if key == "" {
		return nil, false, errEmptyKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[key]
	if !ok {
		return nil, false, nil
	}
	if it.expired(time.Now()) {
		delete(m.items, key)
		return nil, false, nil
	}
	return bytes.Clone(it.value), true, nil
}

// Set stores a copy of value for ttl, or without expiry when ttl is 0.
func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	// ponytail: Set scans every entry at most once per sweepInterval under the lock; switch to an expiry heap if the cache gets large.
	if key == "" {
		return errEmptyKey
	}
	if ttl < 0 {
		return fmt.Errorf("cache: negative ttl %s for %s", ttl, key)
	}
	now := time.Now()
	it := item{value: bytes.Clone(value)}
	if ttl > 0 {
		it.expires = now.Add(ttl)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.Sub(m.lastSweep) >= sweepInterval {
		for k, old := range m.items {
			if old.expired(now) {
				delete(m.items, k)
			}
		}
		m.lastSweep = now
	}
	m.items[key] = it
	return nil
}

// Delete removes key; deleting a missing key is not an error.
func (m *Memory) Delete(_ context.Context, key string) error {
	if key == "" {
		return errEmptyKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, key)
	return nil
}
