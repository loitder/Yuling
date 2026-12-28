// Package node implements compute node lifecycle, heartbeat lease coordination,
// and southbound Node API v1 client pooling for yl-master.
package node

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/internal/ylmaster/store"
	"github.com/loitder/yuling/pkg/errorsx"
)

// Default cluster lease timing constants.
const (
	DefaultHeartbeatInterval = 5 * time.Second
	DefaultNodeLeaseTTL      = 15 * time.Second
)

// NodeBiz defines the business operations for managing compute nodes in yl-master.
type NodeBiz interface {
	HeartbeatInterval() time.Duration
	NodeLeaseTTL() time.Duration
	Register(ctx context.Context, record model.NodeRecord) error
	Heartbeat(ctx context.Context, update model.HeartbeatUpdate) (reregisterRequired bool, err error)
	Deregister(ctx context.Context, nodeID string) error
	List(ctx context.Context) ([]model.NodeRecord, error)
	Get(ctx context.Context, nodeID string) (model.NodeRecord, bool, error)
	RunDoctor(ctx context.Context, nodeID string) (*nodev1.DoctorReport, error)
	Close() error
}

// Config configures the compute node business logic component.
type Config struct {
	ClientPool        *ClientPool
	HeartbeatInterval time.Duration
	NodeLeaseTTL      time.Duration
}

// Biz implements NodeBiz over a store.IStore and southbound ClientPool.
type Biz struct {
	ds                store.IStore
	pool              *ClientPool
	heartbeatInterval time.Duration
	leaseTTL          time.Duration
}

var _ NodeBiz = (*Biz)(nil)

// New constructs a node Biz backed by ds.
func New(ds store.IStore, cfg Config) (*Biz, error) {
	if ds == nil {
		return nil, errors.New("node biz: store must not be nil")
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.NodeLeaseTTL <= 0 {
		cfg.NodeLeaseTTL = DefaultNodeLeaseTTL
	}
	if cfg.NodeLeaseTTL <= cfg.HeartbeatInterval {
		return nil, fmt.Errorf(
			"node biz: NodeLeaseTTL (%s) must exceed HeartbeatInterval (%s)",
			cfg.NodeLeaseTTL,
			cfg.HeartbeatInterval,
		)
	}
	if cfg.ClientPool == nil {
		cfg.ClientPool = NewClientPool(nil)
	}

	return &Biz{
		ds:                ds,
		pool:              cfg.ClientPool,
		heartbeatInterval: cfg.HeartbeatInterval,
		leaseTTL:          cfg.NodeLeaseTTL,
	}, nil
}

// Close releases all pooled southbound gRPC connections to ylet nodes.
func (b *Biz) Close() error {
	return b.pool.Close()
}

// HeartbeatInterval returns the heartbeat interval advertised to joining nodes.
func (b *Biz) HeartbeatInterval() time.Duration {
	return b.heartbeatInterval
}

// NodeLeaseTTL returns the lease expiration window enforced on node heartbeats.
func (b *Biz) NodeLeaseTTL() time.Duration {
	return b.leaseTTL
}

// Register registers or refreshes a compute node in the cluster store.
func (b *Biz) Register(ctx context.Context, record model.NodeRecord) error {
	return b.ds.Nodes().Register(ctx, record)
}

// Heartbeat renews a node's lease and reports whether re-registration is required.
func (b *Biz) Heartbeat(ctx context.Context, update model.HeartbeatUpdate) (bool, error) {
	found, err := b.ds.Nodes().Heartbeat(ctx, update)
	if err != nil {
		return false, err
	}
	return !found, nil
}

// Deregister removes a shutting-down node and evicts its pooled client connection.
func (b *Biz) Deregister(ctx context.Context, nodeID string) error {
	if err := b.ds.Nodes().Deregister(ctx, nodeID); err != nil {
		return err
	}
	b.pool.Evict(nodeID)
	return nil
}

// List returns all registered nodes with their live lease-evaluated states.
func (b *Biz) List(ctx context.Context) ([]model.NodeRecord, error) {
	return b.ds.Nodes().List(ctx)
}

// Get returns a single registered node by nodeID.
func (b *Biz) Get(ctx context.Context, nodeID string) (model.NodeRecord, bool, error) {
	return b.ds.Nodes().Get(ctx, nodeID)
}

// RunDoctor dials nodeID via the dynamic ClientPool and invokes NodeService/RunDoctor.
func (b *Biz) RunDoctor(ctx context.Context, nodeID string) (*nodev1.DoctorReport, error) {
	rec, ok, err := b.ds.Nodes().Get(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrNodeNotFound.WithMessage("node %q not found", nodeID)
	}
	if rec.AdvertiseEndpoint == "" {
		return nil, errorsx.New(http.StatusBadGateway, "node_unreachable", "registered node %q has empty advertise_endpoint", nodeID)
	}

	client, err := b.pool.Get(rec.NodeID, rec.AdvertiseEndpoint)
	if err != nil {
		return nil, errorsx.New(http.StatusBadGateway, "node_unreachable", "%v", err).WithCause(err)
	}
	report, err := client.Doctor(ctx)
	if err != nil {
		return nil, errorsx.New(http.StatusBadGateway, "node_unreachable", "%v", err).WithCause(err)
	}
	return report, nil
}
