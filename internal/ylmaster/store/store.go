// Package store defines the persistence interfaces (IStore and per-resource
// stores) for yl-master. Concrete backends live in subpackages (store/memory
// for M0.5-M3, store/redis for M4).
package store

import (
	"context"
	"net/http"

	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/pkg/errorsx"
)

// ErrNodeNotFound is returned when a requested node ID does not exist in storage.
var ErrNodeNotFound = errorsx.New(http.StatusNotFound, "node_not_found", "node not found")

// IStore is the root datastore factory interface consumed by the biz layer.
type IStore interface {
	Nodes() NodeStore
}

// NodeStore persists and queries compute node registrations and heartbeat leases.
type NodeStore interface {
	Register(ctx context.Context, record model.NodeRecord) error
	Heartbeat(ctx context.Context, update model.HeartbeatUpdate) (found bool, err error)
	Deregister(ctx context.Context, nodeID string) error
	Get(ctx context.Context, nodeID string) (model.NodeRecord, bool, error)
	List(ctx context.Context) ([]model.NodeRecord, error)
}
