package cluvarc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.cluion.com/cluvarc"
)

// recorder collects lifecycle events in order and is safe to use from concurrent runners.
type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(e string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// plain is a module that implements neither Lifecycle nor Runner.
type plain struct{ id cluvarc.ModuleID }

func (m plain) ID() cluvarc.ModuleID { return m.id }

// lifecycle records Start and Stop, returns startErr and stopErr, and calls onStart after Start if set.
type lifecycle struct {
	id       cluvarc.ModuleID
	rec      *recorder
	startErr error
	stopErr  error
	onStart  func()
}

func (m *lifecycle) ID() cluvarc.ModuleID { return m.id }

func (m *lifecycle) Start(context.Context) error {
	m.rec.add("start " + string(m.id))
	if m.onStart != nil {
		m.onStart()
	}
	return m.startErr
}

func (m *lifecycle) Stop(context.Context) error {
	m.rec.add("stop " + string(m.id))
	return m.stopErr
}

// runner records that it ran, then runs the given body.
type runner struct {
	id  cluvarc.ModuleID
	rec *recorder
	run func(ctx context.Context) error
}

func (m *runner) ID() cluvarc.ModuleID { return m.id }

func (m *runner) Run(ctx context.Context) error {
	m.rec.add("run " + string(m.id))
	return m.run(ctx)
}

// finish is a runner body that returns at once, which makes Run shut the app down.
func finish(context.Context) error { return nil }

// waitCancel is a runner body that blocks until Run cancels it.
func waitCancel(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestRegisterRejectsInvalidModules(t *testing.T) {
	tests := []struct {
		name  string
		first []cluvarc.Module
		mods  []cluvarc.Module
		want  error
	}{
		{"uppercase id", nil, []cluvarc.Module{plain{"User"}}, cluvarc.ErrInvalidID},
		{"empty id", nil, []cluvarc.Module{plain{""}}, cluvarc.ErrInvalidID},
		{"empty segment", nil, []cluvarc.Module{plain{"app..user"}}, cluvarc.ErrInvalidID},
		{"leading digit", nil, []cluvarc.Module{plain{"1user"}}, cluvarc.ErrInvalidID},
		{"duplicate across calls", []cluvarc.Module{plain{"user"}}, []cluvarc.Module{plain{"user"}}, cluvarc.ErrDuplicateID},
		{"duplicate in batch", nil, []cluvarc.Module{plain{"user"}, plain{"user"}}, cluvarc.ErrDuplicateID},
		{"nil module", nil, []cluvarc.Module{nil}, cluvarc.ErrNilModule},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := cluvarc.New()
			if err := app.Register(tt.first...); err != nil {
				t.Fatalf("setup Register: %v", err)
			}
			if err := app.Register(tt.mods...); !errors.Is(err, tt.want) {
				t.Fatalf("Register error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestRegisterIsAllOrNothing(t *testing.T) {
	app := cluvarc.New()
	if err := app.Register(plain{"user"}, plain{"Bad"}); !errors.Is(err, cluvarc.ErrInvalidID) {
		t.Fatalf("Register error = %v, want ErrInvalidID", err)
	}
	if err := app.Register(plain{"user"}); err != nil {
		t.Fatalf("user should not be registered by the failed batch: %v", err)
	}
}

func TestRunStartsInOrderAndStopsInReverse(t *testing.T) {
	rec := &recorder{}
	app := cluvarc.New()
	err := app.Register(
		&lifecycle{id: "a", rec: rec},
		plain{"p"},
		&lifecycle{id: "b", rec: rec},
		&runner{id: "r", rec: rec, run: finish},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// p has no Lifecycle, so it must not appear in the events.
	want := []string{"start a", "start b", "run r", "stop b", "stop a"}
	if got := rec.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestStartFailureStopsStartedModulesInReverse(t *testing.T) {
	rec := &recorder{}
	boom := errors.New("boom")
	app := cluvarc.New()
	err := app.Register(
		&lifecycle{id: "a", rec: rec},
		&lifecycle{id: "b", rec: rec},
		&lifecycle{id: "c", rec: rec, startErr: boom},
		&lifecycle{id: "d", rec: rec},
		&runner{id: "r", rec: rec, run: finish},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `"c"`) {
		t.Fatalf("Run error = %v, want boom from c", err)
	}
	// c failed to start, so c and d are never stopped and the runner never runs.
	want := []string{"start a", "start b", "start c", "stop b", "stop a"}
	if got := rec.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestRunnerErrorCancelsOthersAndShutsDown(t *testing.T) {
	rec := &recorder{}
	boom := errors.New("boom")
	app := cluvarc.New()
	err := app.Register(
		&lifecycle{id: "a", rec: rec},
		&runner{id: "waiter", rec: rec, run: waitCancel},
		&runner{id: "failer", rec: rec, run: func(context.Context) error { return boom }},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `"failer"`) {
		t.Fatalf("Run error = %v, want boom from failer", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation of other runners must not be reported: %v", err)
	}
	if got := rec.list(); got[len(got)-1] != "stop a" {
		t.Fatalf("events = %v, want last event stop a", got)
	}
}

func TestContextCancelStopsAppWithoutRunners(t *testing.T) {
	rec := &recorder{}
	started := make(chan struct{})
	app := cluvarc.New()
	if err := app.Register(&lifecycle{id: "a", rec: rec, onStart: func() { close(started) }}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	// Cancel only after Start, otherwise Run would return before starting anything.
	<-started
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
	want := []string{"start a", "stop a"}
	if got := rec.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestShutdownTimeoutWhenRunnerIgnoresCancel(t *testing.T) {
	rec := &recorder{}
	running := make(chan struct{})
	// release lets the stuck runner exit after the test so its goroutine does not leak.
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	app := cluvarc.New(cluvarc.WithShutdownTimeout(50 * time.Millisecond))
	err := app.Register(
		&lifecycle{id: "a", rec: rec},
		// stuck ignores ctx, like a runner that never honors cancellation.
		&runner{id: "stuck", rec: rec, run: func(context.Context) error {
			close(running)
			<-release
			return nil
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	<-running
	cancel()
	if err := <-done; !errors.Is(err, cluvarc.ErrShutdownTimeout) {
		t.Fatalf("Run error = %v, want ErrShutdownTimeout", err)
	}
	if got := rec.list(); got[len(got)-1] != "stop a" {
		t.Fatalf("events = %v, want stop a even after timeout", got)
	}
}

func TestStopErrorsAreJoined(t *testing.T) {
	rec := &recorder{}
	errA, errB := errors.New("stop a failed"), errors.New("stop b failed")
	app := cluvarc.New()
	err := app.Register(
		&lifecycle{id: "a", rec: rec, stopErr: errA},
		&lifecycle{id: "b", rec: rec, stopErr: errB},
		&runner{id: "r", rec: rec, run: finish},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background())
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("Run error = %v, want both stop errors", err)
	}
}

func TestRegisterAfterRunAndRunTwice(t *testing.T) {
	app := cluvarc.New()
	if err := app.Register(&runner{id: "r", rec: &recorder{}, run: finish}); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := app.Register(plain{"late"}); !errors.Is(err, cluvarc.ErrFrozen) {
		t.Fatalf("Register after Run = %v, want ErrFrozen", err)
	}
	if err := app.Run(context.Background()); !errors.Is(err, cluvarc.ErrAlreadyRun) {
		t.Fatalf("second Run = %v, want ErrAlreadyRun", err)
	}
}

func TestRunWithCanceledContextStartsNothing(t *testing.T) {
	rec := &recorder{}
	app := cluvarc.New()
	if err := app.Register(&lifecycle{id: "a", rec: rec}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := app.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	if got := rec.list(); len(got) != 0 {
		t.Fatalf("events = %v, want none", got)
	}
}

func TestRunRejectsNonPositiveShutdownTimeout(t *testing.T) {
	rec := &recorder{}
	app := cluvarc.New(cluvarc.WithShutdownTimeout(0))
	if err := app.Register(&lifecycle{id: "a", rec: rec}); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background()); err == nil {
		t.Fatal("Run should reject a zero shutdown timeout")
	}
	if got := rec.list(); len(got) != 0 {
		t.Fatalf("events = %v, want none", got)
	}
}

func TestMultipleInstancesAreIndependent(t *testing.T) {
	var wg sync.WaitGroup
	for range 2 {
		app := cluvarc.New()
		if err := app.Register(plain{"user"}, &runner{id: "r", rec: &recorder{}, run: finish}); err != nil {
			t.Fatalf("each instance has its own registry: %v", err)
		}
		// Run the apps concurrently so -race catches any shared global state.
		wg.Go(func() {
			if err := app.Run(context.Background()); err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	wg.Wait()
}
