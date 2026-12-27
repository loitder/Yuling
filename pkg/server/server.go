// Package server provides reusable HTTP and gRPC transport servers with
// coordinated context-driven graceful shutdown, aligned with
// github.com/onexstack/onexstack/pkg/server.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"
)

// DefaultShutdownTimeout bounds graceful draining when stopping servers.
const DefaultShutdownTimeout = 5 * time.Second

// Server defines the lifecycle contract for a transport server.
type Server interface {
	// Run serves incoming traffic until GracefulStop is called or an
	// unrecoverable error occurs. Normal shutdown returns nil.
	Run() error

	// GracefulStop drains active requests until completion or ctx expiration.
	GracefulStop(ctx context.Context) error
}

type preBinder interface {
	Listen() (net.Addr, error)
	closeUnusedListener()
}

// Serve starts one or more transport servers concurrently and coordinates
// context-driven graceful shutdown:
//  1. Pre-binds listener-backed servers before serving (rolling back already
//     bound listeners on failure for fail-fast startup).
//  2. Launches each server's Run() concurrently.
//  3. Triggers GracefulStop on all servers as soon as ctx is canceled or any
//     server exits.
func Serve(ctx context.Context, servers ...Server) error {
	active := make([]Server, 0, len(servers))
	for _, srv := range servers {
		if srv != nil {
			active = append(active, srv)
		}
	}
	if len(active) == 0 {
		return nil
	}
	if ctx.Err() != nil {
		for _, srv := range active {
			if pb, ok := srv.(preBinder); ok {
				pb.closeUnusedListener()
			}
		}
		return nil
	}

	bound := make([]preBinder, 0, len(active))
	for _, srv := range active {
		if pb, ok := srv.(preBinder); ok {
			if _, err := pb.Listen(); err != nil {
				for _, prev := range bound {
					prev.closeUnusedListener()
				}
				return err
			}
			bound = append(bound, pb)
		}
	}

	errCh := make(chan error, len(active))
	exited := make(chan struct{})
	var exitOnce sync.Once
	var wg sync.WaitGroup

	for _, srv := range active {
		wg.Add(1)
		go func(child Server) {
			defer wg.Done()
			if err := child.Run(); err != nil {
				errCh <- err
			}
			exitOnce.Do(func() { close(exited) })
		}(srv)
	}

	select {
	case <-ctx.Done():
	case <-exited:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), DefaultShutdownTimeout)
	defer cancel()

	var stopWG sync.WaitGroup
	for _, srv := range active {
		stopWG.Add(1)
		go func(child Server) {
			defer stopWG.Done()
			if err := child.GracefulStop(shutdownCtx); err != nil {
				slog.Warn("graceful server stop did not finish cleanly", "err", err)
			}
		}(srv)
	}
	stopWG.Wait()

	wg.Wait()
	close(errCh)

	var errs []error
	for err := range errCh {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
