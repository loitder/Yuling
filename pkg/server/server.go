// Package server provides reusable HTTP and gRPC transport servers modeled
// after github.com/onexstack/onexstack/pkg/server.
package server

import (
	"context"
	"time"
)

// DefaultShutdownTimeout bounds graceful draining when stopping servers.
const DefaultShutdownTimeout = 10 * time.Second

// Server defines the lifecycle contract for a transport server.
type Server interface {
	// RunOrDie starts the server and terminates the process if serving fails.
	RunOrDie()

	// GracefulStop drains active requests until completion or ctx expiration.
	GracefulStop(ctx context.Context)
}
