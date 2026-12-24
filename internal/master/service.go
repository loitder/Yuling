// Package master implements the Yuling cluster orchestration core (aligned with
// CubeMaster): node management, scheduling, lifecycle reconciliation, and
// southbound calls to ylet nodes over Node API v1.
package master

import (
	"context"
	"errors"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

// NodeBackend abstracts communication with a downstream ylet compute node.
type NodeBackend interface {
	Endpoint() string
	Info(ctx context.Context) (*nodev1.NodeInfo, error)
	Doctor(ctx context.Context) (*nodev1.DoctorReport, error)
}

// Config configures a master orchestration Service.
type Config struct {
	PrimaryNode NodeBackend
}

// Service implements the core cluster orchestration logic independently of
// northbound HTTP/E2B/MCP protocol adapters.
type Service struct {
	primaryNode NodeBackend
}

// New constructs a Service from cfg.
func New(cfg Config) (*Service, error) {
	if cfg.PrimaryNode == nil {
		return nil, errors.New("master: PrimaryNode must not be nil")
	}
	return &Service{primaryNode: cfg.PrimaryNode}, nil
}

// PrimaryNodeEndpoint returns the configured primary compute node endpoint.
func (s *Service) PrimaryNodeEndpoint() string {
	return s.primaryNode.Endpoint()
}

// GetPrimaryNodeInfo fetches runtime identity and health summary from the primary ylet node.
func (s *Service) GetPrimaryNodeInfo(ctx context.Context) (*nodev1.NodeInfo, error) {
	return s.primaryNode.Info(ctx)
}

// RunPrimaryNodeDoctor triggers a deep host readiness check on the primary ylet node.
func (s *Service) RunPrimaryNodeDoctor(ctx context.Context) (*nodev1.DoctorReport, error) {
	return s.primaryNode.Doctor(ctx)
}
