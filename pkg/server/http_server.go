package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"

	"github.com/loitder/yuling/pkg/options"
)

var _ Server = (*HTTPServer)(nil)

// HTTPServer wraps a standard net/http.Server configured via options.InsecureServingOptions.
type HTTPServer struct {
	srv *http.Server
}

// NewHTTPServer constructs an HTTPServer from opts and handler.
//
// opts.Timeout is applied as ReadHeaderTimeout only so long-lived streaming
// routes (such as /mcp) are not cut off mid-stream.
func NewHTTPServer(opts *options.InsecureServingOptions, handler http.Handler) *HTTPServer {
	return &HTTPServer{
		srv: &http.Server{
			Addr:              opts.Addr,
			Handler:           handler,
			ReadHeaderTimeout: opts.Timeout,
		},
	}
}

// RunOrDie starts listening and serving HTTP requests, exiting the process on
// any unrecoverable error.
func (s *HTTPServer) RunOrDie() {
	slog.Info("starting HTTP server", "addr", s.srv.Addr)
	if err := s.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP server exited with error", "addr", s.srv.Addr, "err", err)
		os.Exit(1)
	}
}

// GracefulStop drains active HTTP connections within ctx's deadline, falling
// back to a hard Close if ctx expires so streaming connections cannot hang.
func (s *HTTPServer) GracefulStop(ctx context.Context) {
	slog.Info("gracefully stopping HTTP server", "addr", s.srv.Addr)
	if err := s.srv.Shutdown(ctx); err != nil {
		slog.Warn("HTTP graceful shutdown timed out, forcing close", "addr", s.srv.Addr, "err", err)
		_ = s.srv.Close()
	}
}
