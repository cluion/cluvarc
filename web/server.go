package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/cluion/cluvarc"
)

// Default server timeouts.
// ReadHeaderTimeout guards against clients that send headers slowly, and ReadTimeout against slow bodies.
// WriteTimeout bounds each response; a streaming handler extends its own deadline with http.ResponseController.
const (
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultReadTimeout       = 30 * time.Second
	DefaultWriteTimeout      = 60 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
)

// ServerOption configures a Server.
type ServerOption func(*serverConfig)

type serverConfig struct {
	readHeader, read, write, idle time.Duration
}

// ReadHeaderTimeout sets how long reading the request headers may take, DefaultReadHeaderTimeout by default; 0 means no limit.
func ReadHeaderTimeout(d time.Duration) ServerOption {
	return func(c *serverConfig) { c.readHeader = d }
}

// ReadTimeout sets how long reading a whole request may take, DefaultReadTimeout by default; 0 means no limit.
func ReadTimeout(d time.Duration) ServerOption { return func(c *serverConfig) { c.read = d } }

// WriteTimeout sets how long writing a response may take, DefaultWriteTimeout by default; 0 means no limit.
func WriteTimeout(d time.Duration) ServerOption { return func(c *serverConfig) { c.write = d } }

// IdleTimeout sets how long a keep-alive connection may wait for the next request, DefaultIdleTimeout by default; 0 means no limit.
func IdleTimeout(d time.Duration) ServerOption { return func(c *serverConfig) { c.idle = d } }

// Server is the HTTP server module.
// It listens in Start, serves in Run, and on shutdown stops accepting connections and waits for in-flight requests.
// Register it after the modules its routes use, so it stops first and they stay available while requests drain.
type Server struct {
	addr string
	srv  *http.Server
	log  *slog.Logger
	mu   sync.Mutex
	ln   net.Listener
}

// NewServer creates the HTTP server module for addr, such as ":8080".
func NewServer(addr string, h http.Handler, log *slog.Logger, opts ...ServerOption) *Server {
	if h == nil || log == nil {
		panic("web: NewServer requires a handler and a logger")
	}
	cfg := serverConfig{readHeader: DefaultReadHeaderTimeout, read: DefaultReadTimeout, write: DefaultWriteTimeout, idle: DefaultIdleTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: cfg.readHeader,
		ReadTimeout:       cfg.read,
		WriteTimeout:      cfg.write,
		IdleTimeout:       cfg.idle,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	return &Server{addr: addr, log: log, srv: srv}
}

// ID returns "framework.http", so an App can register only one Server.
func (s *Server) ID() cluvarc.ModuleID { return "framework.http" }

// Start opens the listener, so an unusable address fails startup before any runner starts.
func (s *Server) Start(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("web: listen: %w", err)
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	s.log.Info("http server listening", "addr", ln.Addr().String())
	return nil
}

// Addr returns the listening address, or nil before Start.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Run serves until ctx is canceled, then stops accepting connections and waits for in-flight requests.
// The app's shutdown timeout bounds the wait; when it runs out, Stop closes the remaining connections.
func (s *Server) Run(ctx context.Context) error {
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()
	if ln == nil {
		return errors.New("web: Run called before Start")
	}
	served := make(chan error, 1)
	go func() { served <- s.srv.Serve(ln) }()
	select {
	case err := <-served:
		return fmt.Errorf("web: serve: %w", err)
	case <-ctx.Done():
	}
	err := s.srv.Shutdown(context.WithoutCancel(ctx))
	<-served
	if err != nil {
		return fmt.Errorf("web: shutdown: %w", err)
	}
	s.log.Info("http server drained")
	return nil
}

// Stop closes the listener and any connections still open; after a graceful Run nothing is left to close.
func (s *Server) Stop(context.Context) error {
	err := s.srv.Close()
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()
	// Serve closes the listener itself, so only a listener that never served is closed here.
	if cerr := ln.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
		err = errors.Join(err, cerr)
	}
	if err != nil {
		return fmt.Errorf("web: close: %w", err)
	}
	return nil
}
