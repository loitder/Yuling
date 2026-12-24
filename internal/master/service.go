// Package master implements the Yuling cluster orchestration core (aligned with
// CubeMaster): dynamic node registration & lease heartbeats, pooled southbound
// Node API v1 calls, scheduling, and lifecycle reconciliation.
package master

import (
	"context"
	"errors"
	"fmt"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

// Config configures a master orchestration Service.
type Config struct {
	Registry          NodeRegistry
	ClientPool        *ClientPool
	HeartbeatInterval time.Duration
	NodeLeaseTTL      time.Duration
}

// Service implements the core cluster orchestration logic independently of
// northbound HTTP/E2B/MCP protocol adapters.
type Service struct {
	registry          NodeRegistry
	pool              *ClientPool
	heartbeatInterval time.Duration
	leaseTTL          time.Duration
}

// New constructs a Service from cfg, applying safe defaults where omitted.
func New(cfg Config) (*Service, error) {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.NodeLeaseTTL <= 0 {
		cfg.NodeLeaseTTL = DefaultNodeLeaseTTL
	}
	if cfg.NodeLeaseTTL <= cfg.HeartbeatInterval {
		return nil, fmt.Errorf(
			"master: NodeLeaseTTL (%s) must exceed HeartbeatInterval (%s)",
			cfg.NodeLeaseTTL,
			cfg.HeartbeatInterval,
		)
	}
	if cfg.Registry == nil {
		cfg.Registry = NewMemoryNodeRegistry(cfg.NodeLeaseTTL)
	}
	if cfg.ClientPool == nil {
		cfg.ClientPool = NewClientPool(nil)
	}

	return &Service{
		registry:          cfg.Registry,
		pool:              cfg.ClientPool,
		heartbeatInterval: cfg.HeartbeatInterval,
		leaseTTL:          cfg.NodeLeaseTTL,
	}, nil
}

// Close releases all pooled southbound gRPC connections to ylet nodes.
func (s *Service) Close() error {
	return s.pool.Close()
}

// HeartbeatInterval returns the heartbeat interval advertised to joining nodes.
func (s *Service) HeartbeatInterval() time.Duration {
	return s.heartbeatInterval
}

// NodeLeaseTTL returns the lease expiration window enforced on node heartbeats.
func (s *Service) NodeLeaseTTL() time.Duration {
	return s.leaseTTL
}

// RegisterNode registers or refreshes a compute node in the cluster registry.
func (s *Service) RegisterNode(ctx context.Context, record NodeRecord) error {
	return s.registry.Register(ctx, record)
}

// HeartbeatNode renews a node's lease and reports whether re-registration is required.
func (s *Service) HeartbeatNode(ctx context.Context, update HeartbeatUpdate) (reregisterRequired bool, err error) {
	found, err := s.registry.Heartbeat(ctx, update)
	if err != nil {
		return false, err
	}
	return !found, nil
}

// DeregisterNode removes a shutting-down node and evicts its pooled client connection.
func (s *Service) DeregisterNode(ctx context.Context, nodeID string) error {
	if err := s.registry.Deregister(ctx, nodeID); err != nil {
		return err
	}
	s.pool.Evict(nodeID)
	return nil
}

// ListNodes returns all registered nodes with their live lease-evaluated states.
func (s *Service) ListNodes(ctx context.Context) ([]NodeRecord, error) {
	return s.registry.List(ctx)
}

// GetNode returns a single registered node by nodeID.
func (s *Service) GetNode(ctx context.Context, nodeID string) (NodeRecord, bool, error) {
	return s.registry.Get(ctx, nodeID)
}

// RunNodeDoctor dials nodeID via the dynamic ClientPool and invokes NodeService/RunDoctor.
func (s *Service) RunNodeDoctor(ctx context.Context, nodeID string) (*nodev1.DoctorReport, error) {
	rec, ok, err := s.registry.Get(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNodeNotFound, nodeID)
	}
	if rec.AdvertiseEndpoint == "" {
		return nil, errors.New("master: registered node has empty advertise_endpoint")
	}

	client, err := s.pool.Get(rec.NodeID, rec.AdvertiseEndpoint)
	if err != nil {
		return nil, err
	}
	return client.Doctor(ctx)
}
