// Package memory provides an in-memory implementation of store.IStore for
// single-node and M0.5-M3 deployments.
package memory

import (
	"time"

	"github.com/loitder/yuling/internal/ylmaster/store"
)

var _ store.IStore = (*Store)(nil)

// Store implements store.IStore backed by concurrency-safe in-memory maps.
type Store struct {
	nodes *nodeStore
}

// NewStore creates an in-memory Store with the given node lease TTL.
func NewStore(leaseTTL time.Duration) *Store {
	return &Store{
		nodes: newNodeStore(leaseTTL),
	}
}

// Nodes returns the in-memory NodeStore implementation.
func (s *Store) Nodes() store.NodeStore {
	return s.nodes
}
