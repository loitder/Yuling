// Package biz aggregates the domain business logic services for yl-master
// behind the IBiz interface, decoupling transport handlers from storage.
package biz

import (
	"time"

	nodebiz "github.com/loitder/yuling/internal/ylmaster/biz/node"
	"github.com/loitder/yuling/internal/ylmaster/store"
)

// Re-exported default cluster lease timing constants.
const (
	DefaultHeartbeatInterval = nodebiz.DefaultHeartbeatInterval
	DefaultNodeLeaseTTL      = nodebiz.DefaultNodeLeaseTTL
)

// IBiz is the root business logic facade consumed by HTTP and gRPC handlers.
// When cmd/yl-api is split into a standalone binary in multi-cluster deployments,
// a remote gRPC client implementing IBiz can be injected into handler/http directly.
type IBiz interface {
	Nodes() nodebiz.NodeBiz
	Close() error
}

// Config configures yl-master's business logic layer.
type Config struct {
	ClientPool        *nodebiz.ClientPool
	HeartbeatInterval time.Duration
	NodeLeaseTTL      time.Duration
}

// Biz implements IBiz over a store.IStore.
type Biz struct {
	nodes *nodebiz.Biz
}

var _ IBiz = (*Biz)(nil)

// NewBiz constructs the yl-master business layer backed by ds.
func NewBiz(ds store.IStore, cfg Config) (*Biz, error) {
	nodes, err := nodebiz.New(ds, nodebiz.Config{
		ClientPool:        cfg.ClientPool,
		HeartbeatInterval: cfg.HeartbeatInterval,
		NodeLeaseTTL:      cfg.NodeLeaseTTL,
	})
	if err != nil {
		return nil, err
	}
	return &Biz{nodes: nodes}, nil
}

// Nodes returns the compute node business logic service.
func (b *Biz) Nodes() nodebiz.NodeBiz {
	return b.nodes
}

// Close releases resources held by business services (e.g. southbound client pools).
func (b *Biz) Close() error {
	return b.nodes.Close()
}
