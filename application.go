package cluvarc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// DefaultShutdownTimeout is the default total time allowed for shutdown.
const DefaultShutdownTimeout = 30 * time.Second

// Errors returned by Register and Run.
var (
	ErrInvalidID       = errors.New("cluvarc: invalid module id")
	ErrDuplicateID     = errors.New("cluvarc: duplicate module id")
	ErrNilModule       = errors.New("cluvarc: nil module")
	ErrFrozen          = errors.New("cluvarc: registration is frozen after Run")
	ErrAlreadyRun      = errors.New("cluvarc: app has already run")
	ErrShutdownTimeout = errors.New("cluvarc: runners did not return before shutdown timeout")
)

// App is an application instance with its own module registry and lifecycle state; it shares no global state.
// Create it with New; the zero value is not usable.
type App struct {
	mu              sync.Mutex
	modules         []Module
	ids             map[ModuleID]struct{}
	frozen          bool
	shutdownTimeout time.Duration
}

// Option configures an App.
type Option func(*App)

// ShutdownTimeout sets the total time allowed for shutdown, covering both waiting for runners and every module's Stop.
func ShutdownTimeout(d time.Duration) Option {
	return func(a *App) { a.shutdownTimeout = d }
}

// New creates an App.
func New(opts ...Option) *App {
	a := &App{ids: make(map[ModuleID]struct{}), shutdownTimeout: DefaultShutdownTimeout}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// Register adds modules in order; registration order is start order, and shutdown runs in reverse.
// If any module is invalid, none of the batch is registered.
func (a *App) Register(mods ...Module) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frozen {
		return ErrFrozen
	}
	batch := make(map[ModuleID]struct{}, len(mods))
	for i, m := range mods {
		if m == nil {
			return fmt.Errorf("%w at position %d", ErrNilModule, i)
		}
		id := m.ID()
		if err := validateID(id); err != nil {
			return err
		}
		_, registered := a.ids[id]
		_, repeated := batch[id]
		if registered || repeated {
			return fmt.Errorf("%w: %q", ErrDuplicateID, id)
		}
		batch[id] = struct{}{}
	}
	maps.Copy(a.ids, batch)
	a.modules = append(a.modules, mods...)
	return nil
}

// Run starts modules in registration order, runs the runners, and shuts down in reverse order once ctx is canceled or any runner returns.
// Shutdown uses a separate context bounded by the shutdown timeout.
// Run returns nil on a clean shutdown; errors from start, run and stop are joined.
// Each App can run only once.
func (a *App) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mods, err := a.freeze()
	if err != nil {
		return err
	}
	n, err := start(ctx, mods)
	if err != nil {
		return errors.Join(err, a.shutdown(ctx, mods[:n], nil))
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runners := run(runCtx, cancel, mods)
	<-runCtx.Done()
	return a.shutdown(ctx, mods, runners)
}

func (a *App) freeze() ([]Module, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frozen {
		return nil, ErrAlreadyRun
	}
	if a.shutdownTimeout <= 0 {
		return nil, fmt.Errorf("cluvarc: shutdown timeout must be positive, got %s", a.shutdownTimeout)
	}
	a.frozen = true
	return a.modules, nil
}

// start starts modules in order and returns how many were processed successfully.
func start(ctx context.Context, mods []Module) (int, error) {
	for i, m := range mods {
		lc, ok := m.(Lifecycle)
		if !ok {
			continue
		}
		if err := lc.Start(ctx); err != nil {
			return i, fmt.Errorf("cluvarc: start %q: %w", m.ID(), err)
		}
	}
	return len(mods), nil
}

// run executes all runners concurrently; when one returns, the rest are canceled, and the joined error is sent once all have returned.
func run(ctx context.Context, cancel context.CancelFunc, mods []Module) <-chan error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, m := range mods {
		r, ok := m.(Runner)
		if !ok {
			continue
		}
		wg.Go(func() {
			defer cancel()
			err := r.Run(ctx)
			if err == nil || (ctx.Err() != nil && errors.Is(err, context.Canceled)) {
				return
			}
			mu.Lock()
			errs = append(errs, fmt.Errorf("cluvarc: run %q: %w", m.ID(), err))
			mu.Unlock()
		})
	}
	done := make(chan error, 1)
	go func() {
		wg.Wait()
		done <- errors.Join(errs...)
	}()
	return done
}

// shutdown waits for runners to return, then stops started modules in reverse order, all within one time limit.
func (a *App) shutdown(ctx context.Context, started []Module, runners <-chan error) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout)
	defer cancel()
	var errs []error
	if runners != nil {
		select {
		case err := <-runners:
			errs = append(errs, err)
		case <-sctx.Done():
			errs = append(errs, fmt.Errorf("%w (%s)", ErrShutdownTimeout, a.shutdownTimeout))
		}
	}
	for _, m := range slices.Backward(started) {
		lc, ok := m.(Lifecycle)
		if !ok {
			continue
		}
		if err := lc.Stop(sctx); err != nil {
			errs = append(errs, fmt.Errorf("cluvarc: stop %q: %w", m.ID(), err))
		}
	}
	return errors.Join(errs...)
}
