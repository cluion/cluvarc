package cache_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cluion/cluvarc/cache"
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

// result is what one Remember call returned.
type result struct {
	u   user
	err error
}

// remember starts Remember in a goroutine and returns where its result arrives.
func remember(ctx context.Context, s cache.Store, key string, fn func(context.Context) (user, error)) <-chan result {
	out := make(chan result, 1)
	go func() {
		u, err := cache.Remember(ctx, s, key, time.Minute, fn)
		out <- result{u, err}
	}()
	return out
}

func TestRememberMergesConcurrentMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		m, other := cache.NewMemory(), cache.NewMemory()
		release := make(chan struct{})
		var mu sync.Mutex
		calls := map[string]int{}
		load := func(name string) func(context.Context) (user, error) {
			return func(context.Context) (user, error) {
				mu.Lock()
				calls[name]++
				mu.Unlock()
				<-release
				return user{ID: 1, Name: name}, nil
			}
		}
		var waits []<-chan result
		for range 5 {
			waits = append(waits, remember(ctx, m, "user:1", load("a")))
		}
		// Another key, or the same key in another store, is loaded on its own.
		b, c := remember(ctx, m, "user:2", load("b")), remember(ctx, other, "user:1", load("c"))
		synctest.Wait()
		close(release)
		for _, w := range waits {
			if r := <-w; r.err != nil || r.u != (user{ID: 1, Name: "a"}) {
				t.Errorf("merged Remember = %+v, %v", r.u, r.err)
			}
		}
		if r, s := <-b, <-c; r.u.Name != "b" || s.u.Name != "c" {
			t.Errorf("separate loads returned %q and %q, want b and c", r.u.Name, s.u.Name)
		}
		if calls["a"] != 1 || calls["b"] != 1 || calls["c"] != 1 {
			t.Errorf("loads = %v, want one per key and store", calls)
		}
		// A finished load is not reused: once the entry is gone, the next miss loads again.
		m.Delete(ctx, "user:1")
		if r := <-remember(ctx, m, "user:1", load("d")); r.u.Name != "d" {
			t.Errorf("Remember after Delete = %+v, %v; want a new load", r.u, r.err)
		}
	})
}

// Every caller gets the value as the cache holds it, so a field that JSON leaves out is zero after a miss as after a hit.
func TestRememberReturnsWhatItCaches(t *testing.T) {
	type file struct {
		Name string `json:"name"`
		Path string `json:"-"`
	}
	m := cache.NewMemory()
	for range 2 {
		got, err := cache.Remember(t.Context(), m, "file:1", time.Minute, func(context.Context) (file, error) {
			return file{Name: "a.txt", Path: "uploads/a.txt"}, nil
		})
		if err != nil || got != (file{Name: "a.txt"}) {
			t.Fatalf("Remember = %+v, %v; want the Path that JSON leaves out to be zero", got, err)
		}
	}
}

// heldStore makes the next Get, once armed, wait after reading the store until hold is closed.
type heldStore struct {
	cache.Store
	mu   sync.Mutex
	hold chan struct{}
}

func (h *heldStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b, ok, err := h.Store.Get(ctx, key)
	h.mu.Lock()
	hold := h.hold
	h.hold = nil
	h.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return b, ok, err
}

// A caller that missed just before another caller cached the value, and looks for a load just after it ended, gets that value without loading again.
func TestRememberAfterALoadThatJustEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		hold := make(chan struct{})
		s := &heldStore{Store: cache.NewMemory(), hold: hold}
		late := remember(ctx, s, "user:1", func(context.Context) (user, error) { return user{Name: "late"}, nil })
		synctest.Wait()
		if r := <-remember(ctx, s, "user:1", func(context.Context) (user, error) { return user{Name: "first"}, nil }); r.err != nil || r.u.Name != "first" {
			t.Fatalf("first Remember = %+v, %v", r.u, r.err)
		}
		close(hold)
		if r := <-late; r.err != nil || r.u.Name != "first" {
			t.Fatalf("late Remember = %+v, %v; want the cached value, not a load of its own", r.u, r.err)
		}
	})
}

func TestRememberSharesErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		m := cache.NewMemory()
		boom, release := errors.New("boom"), make(chan struct{})
		first := remember(ctx, m, "k", func(context.Context) (user, error) { <-release; return user{}, boom })
		synctest.Wait()
		second := remember(ctx, m, "k", func(context.Context) (user, error) { return user{Name: "own"}, nil })
		synctest.Wait()
		close(release)
		for _, w := range []<-chan result{first, second} {
			if r := <-w; !errors.Is(r.err, boom) {
				t.Errorf("Remember = %+v, %v; want the shared error", r.u, r.err)
			}
		}
	})
}

func TestRememberWaitersLoadWhenTheLoaderGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := cache.NewMemory()
		own := func(context.Context) (user, error) { return user{Name: "own"}, nil }

		// The caller that loads is canceled: instead of getting its error, the waiting callers merge again and one of them loads.
		ctx, cancel := context.WithCancel(context.Background())
		first := remember(ctx, m, "canceled", func(ctx context.Context) (user, error) { <-ctx.Done(); return user{}, ctx.Err() })
		synctest.Wait()
		var loads atomic.Int64
		counted := func(context.Context) (user, error) { return user{Name: strconv.FormatInt(loads.Add(1), 10)}, nil }
		waiters := []<-chan result{remember(context.Background(), m, "canceled", counted), remember(context.Background(), m, "canceled", counted)}
		synctest.Wait()
		cancel()
		if r := <-first; !errors.Is(r.err, context.Canceled) {
			t.Errorf("canceled loader = %v, want context.Canceled", r.err)
		}
		for _, w := range waiters {
			if r := <-w; r.err != nil || r.u.Name != "1" {
				t.Errorf("waiter of a canceled loader = %+v, %v; want the one new load", r.u, r.err)
			}
		}
		if n := loads.Load(); n != 1 {
			t.Errorf("waiters of a canceled loader loaded %d times, want once", n)
		}

		// A loader that finishes despite its canceled ctx still shares its value.
		ctx, cancel = context.WithCancel(context.Background())
		first = remember(ctx, m, "finished", func(ctx context.Context) (user, error) { <-ctx.Done(); return user{Name: "a"}, nil })
		synctest.Wait()
		second := remember(context.Background(), m, "finished", own)
		synctest.Wait()
		cancel()
		if r, s := <-first, <-second; r.u.Name != "a" || s.u.Name != "a" {
			t.Errorf("a canceled loader that finished returned %+v and its waiter %+v, want both a", r, s)
		}

		// The loader panics: a waiting caller loads instead, and the key is not left waiting.
		release := make(chan struct{})
		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			cache.Remember(context.Background(), m, "panics", time.Minute, func(context.Context) (user, error) { <-release; panic("boom") })
		}()
		synctest.Wait()
		second = remember(context.Background(), m, "panics", own)
		synctest.Wait()
		close(release)
		if p := <-panicked; p != "boom" {
			t.Errorf("loader recovered %v, want its panic", p)
		}
		if r := <-second; r.err != nil || r.u.Name != "own" {
			t.Errorf("waiter of a panicking loader = %+v, %v; want its own load", r.u, r.err)
		}
		m.Delete(context.Background(), "panics")
		if r := <-remember(context.Background(), m, "panics", own); r.err != nil {
			t.Errorf("Remember after a panic = %v", r.err)
		}
	})
}

func TestRememberWaiterStopsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := cache.NewMemory()
		release := make(chan struct{})
		first := remember(context.Background(), m, "k", func(context.Context) (user, error) { <-release; return user{Name: "a"}, nil })
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		second := remember(ctx, m, "k", func(context.Context) (user, error) { return user{Name: "own"}, nil })
		synctest.Wait()
		cancel()
		if r := <-second; !errors.Is(r.err, context.Canceled) {
			t.Errorf("canceled waiter = %+v, %v; want context.Canceled", r.u, r.err)
		}
		close(release)
		if r := <-first; r.err != nil || r.u.Name != "a" {
			t.Errorf("loader = %+v, %v", r.u, r.err)
		}
	})
}

func TestRememberWaiterOfAnotherType(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		m := cache.NewMemory()
		release := make(chan struct{})
		first := remember(ctx, m, "k", func(context.Context) (user, error) { <-release; return user{Name: "a"}, nil })
		synctest.Wait()
		second := make(chan int, 1)
		go func() {
			n, _ := cache.Remember(ctx, m, "k", time.Minute, func(context.Context) (int, error) { return 7, nil })
			second <- n
		}()
		synctest.Wait()
		close(release)
		<-first
		if n := <-second; n != 7 {
			t.Errorf("waiter whose type the shared value does not decode into = %d, want its own load", n)
		}
	})
}

// sliceStore cannot be a map key, so Remember cannot merge its misses.
type sliceStore struct {
	*cache.Memory
	tags []string
}

func TestRememberWithAStoreThatIsNotComparable(t *testing.T) {
	s := sliceStore{cache.NewMemory(), nil}
	u, err := cache.Remember(context.Background(), s, "k", time.Minute, func(context.Context) (user, error) { return user{Name: "a"}, nil })
	if err != nil || u.Name != "a" {
		t.Fatalf("Remember = %+v, %v", u, err)
	}
}
