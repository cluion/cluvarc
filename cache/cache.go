// Package cache defines the cache contract, an in-memory store and the Remember helper.
package cache

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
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
// A cached value that no longer decodes into T, such as after T changed, counts as a miss and is replaced.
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
	v, err := fn(ctx)
	if err != nil {
		return zero, err
	}
	b, err = json.Marshal(v)
	if err != nil {
		return zero, fmt.Errorf("cache: encode %s: %w", key, err)
	}
	if err := s.Set(ctx, key, b, ttl); err != nil {
		return zero, err
	}
	return v, nil
}

// sweepInterval bounds how often Set scans for expired entries.
const sweepInterval = time.Minute

// Memory is an in-process Store; it copies values in and out, so callers cannot change what is cached.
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
// ponytail: Set scans every entry at most once per sweepInterval under the lock; switch to an expiry heap if the cache gets large.
func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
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

// Len returns the number of stored entries, including expired ones not yet removed.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}
