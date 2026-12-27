package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/loitder/yuling/pkg/options"
)

var (
	_ Server    = (*HTTPServer)(nil)
	_ preBinder = (*HTTPServer)(nil)
)

// HTTPServer wraps a standard net/http.Server configured via options.InsecureServingOptions.
type HTTPServer struct {
	listener
	srv *http.Server
}

// NewHTTPServer constructs an HTTPServer from opts and handler.
//
// opts.Timeout is applied as ReadHeaderTimeout only. Unlike onexstack, no
// Read/WriteTimeout is set so long-lived streaming routes such as /mcp are
// not cut off mid-stream.
func NewHTTPServer(opts *options.InsecureServingOptions, handler http.Handler) (*HTTPServer, error) {
	if opts == nil {
		return nil, errors.New("server: http options must not be nil")
	}
	if handler == nil {
		return nil, errors.New("server: http handler must not be nil")
	}

	return &HTTPServer{
		listener: listener{network: "tcp", addr: opts.Addr},
		srv: &http.Server{
			Addr:              opts.Addr,
			Handler:           handler,
			ReadHeaderTimeout: opts.Timeout,
		},
	}, nil
}

// Run binds the listener if not already bound and serves HTTP requests until
// GracefulStop is called or an unrecoverable error occurs.
func (s *HTTPServer) Run() error {
	ln, err := s.take()
	if err != nil || ln == nil {
		return err
	}
	defer func() { _ = ln.Close() }()

	slog.Info("starting HTTP server", "addr", ln.display)
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// GracefulStop drains active HTTP connections within ctx's deadline, falling
// back to a hard Close if ctx expires so streaming connections cannot hang.
func (s *HTTPServer) GracefulStop(ctx context.Context) error {
	if !s.stop() {
		return nil
	}

	if err := s.srv.Shutdown(ctx); err != nil {
		slog.Warn("HTTP graceful shutdown timed out, forcing close", "err", err)
		_ = s.srv.Close()
		return err
	}
	return nil
}
