package cache_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.cluion.com/cluvarc/cache"
)

var _ cache.Store = (*cache.Memory)(nil)

func TestMemoryTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		m := cache.NewMemory()
		if err := m.Set(ctx, "short", []byte("a"), time.Second); err != nil {
			t.Fatal(err)
		}
		if err := m.Set(ctx, "forever", []byte("b"), 0); err != nil {
			t.Fatal(err)
		}
		if v, ok, err := m.Get(ctx, "short"); err != nil || !ok || string(v) != "a" {
			t.Fatalf("Get(short) = %q, %v, %v", v, ok, err)
		}
		time.Sleep(time.Second)
		if _, ok, _ := m.Get(ctx, "short"); ok {
			t.Fatal("short should expire after its ttl")
		}
		if _, ok, _ := m.Get(ctx, "forever"); !ok {
			t.Fatal("a ttl of 0 should not expire")
		}
	})
}

func TestMemorySweepsExpiredEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		m := cache.NewMemory()
		for i := range 10 {
			m.Set(ctx, strconv.Itoa(i), nil, time.Second)
		}
		time.Sleep(time.Minute)
		m.Set(ctx, "new", nil, 0)
		if n := m.Len(); n != 1 {
			t.Fatalf("Len = %d after a sweep, want only the new entry", n)
		}
	})
}

func TestMemoryCopiesValues(t *testing.T) {
	ctx := context.Background()
	m := cache.NewMemory()
	in := []byte("abc")
	m.Set(ctx, "k", in, 0)
	in[0] = 'x'
	out, _, _ := m.Get(ctx, "k")
	out[1] = 'y'
	if again, _, _ := m.Get(ctx, "k"); string(again) != "abc" {
		t.Fatalf("cached value changed to %q", again)
	}
}

func TestMemoryErrors(t *testing.T) {
	ctx := context.Background()
	m := cache.NewMemory()
	if err := m.Set(ctx, "k", nil, -time.Second); err == nil {
		t.Fatal("negative ttl should be rejected")
	}
	if _, _, err := m.Get(ctx, ""); err == nil {
		t.Fatal("empty key should be rejected")
	}
	if err := m.Set(ctx, "", nil, 0); err == nil {
		t.Fatal("empty key should be rejected")
	}
	if err := m.Delete(ctx, ""); err == nil {
		t.Fatal("empty key should be rejected")
	}
	if err := m.Delete(ctx, "missing"); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
}

func TestMemoryConcurrentUse(t *testing.T) {
	ctx := context.Background()
	m := cache.NewMemory()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			key := strconv.Itoa(i % 2)
			for range 200 {
				m.Set(ctx, key, []byte(key), time.Minute)
				m.Get(ctx, key)
				m.Delete(ctx, key)
			}
		})
	}
	wg.Wait()
}

type user struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func TestRemember(t *testing.T) {
	ctx := context.Background()
	m := cache.NewMemory()
	calls := 0
	load := func(context.Context) (user, error) {
		calls++
		return user{ID: 1, Name: "Ada"}, nil
	}
	for range 2 {
		u, err := cache.Remember(ctx, m, "user:1", time.Minute, load)
		if err != nil || u != (user{ID: 1, Name: "Ada"}) {
			t.Fatalf("Remember = %+v, %v", u, err)
		}
	}
	if calls != 1 {
		t.Fatalf("loader ran %d times, want once", calls)
	}

	m.Set(ctx, "user:2", []byte(`"not a user"`), 0)
	if u, err := cache.Remember(ctx, m, "user:2", time.Minute, load); err != nil || u.Name != "Ada" {
		t.Fatalf("an undecodable entry should be reloaded: %+v, %v", u, err)
	}

	boom := errors.New("boom")
	_, err := cache.Remember(ctx, m, "user:3", time.Minute, func(context.Context) (user, error) { return user{}, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("Remember error = %v", err)
	}
	if _, ok, _ := m.Get(ctx, "user:3"); ok {
		t.Fatal("a failed load must not be cached")
	}
	if _, err := cache.Remember(ctx, m, "bad", -1, load); err == nil {
		t.Fatal("Remember should report the store's Set error")
	}
	if _, err := cache.Remember(ctx, m, "", time.Minute, load); err == nil {
		t.Fatal("Remember should report the store's Get error")
	}
	if _, err := cache.Remember(ctx, m, "chan", time.Minute, func(context.Context) (chan int, error) { return nil, nil }); err == nil {
		t.Fatal("Remember should report values that cannot be encoded")
	}
}
