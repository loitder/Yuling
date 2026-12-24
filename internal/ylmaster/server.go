// Package ylmaster assembles and runs the yl-master control plane daemon by
// coordinating internal/master (ClusterService gRPC + NodeRegistry + ClientPool)
// and internal/apiserver (northbound HTTP/E2B/MCP gateway).
package ylmaster

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
)

var _ apiserver.MasterService = (*master.Service)(nil)

// Config holds the subsystem configurations required to assemble yl-master.
type Config struct {
	APIServer   apiserver.Config
	Master      master.Config
	ClusterGRPC master.ClusterGRPCConfig
}

type completedConfig struct {
	*Config
}

// CompletedConfig guarantees Config.Complete has been called before constructing a Server.
type CompletedConfig struct {
	*completedConfig
}

// Complete fills any unset subsystem defaults and returns a CompletedConfig.
func (c *Config) Complete() CompletedConfig {
	cfg := *c
	if cfg.APIServer.Addr == "" {
		cfg.APIServer.Addr = apiserver.DefaultAddr
	}
	if cfg.APIServer.ReadHeaderTimeout <= 0 {
		cfg.APIServer.ReadHeaderTimeout = apiserver.DefaultReadHeaderTimeout
	}
	if cfg.APIServer.ShutdownTimeout <= 0 {
		cfg.APIServer.ShutdownTimeout = apiserver.DefaultShutdownTimeout
	}
	if cfg.Master.HeartbeatInterval <= 0 {
		cfg.Master.HeartbeatInterval = master.DefaultHeartbeatInterval
	}
	if cfg.Master.NodeLeaseTTL <= 0 {
		cfg.Master.NodeLeaseTTL = master.DefaultNodeLeaseTTL
	}
	if cfg.ClusterGRPC.ListenEndpoint == "" {
		cfg.ClusterGRPC.ListenEndpoint = master.DefaultClusterGRPCAddr
	}
	if cfg.ClusterGRPC.ShutdownTimeout <= 0 {
		cfg.ClusterGRPC.ShutdownTimeout = master.DefaultShutdownTimeout
	}
	return CompletedConfig{&completedConfig{Config: &cfg}}
}

// Server coordinates the lifecycles of master.Service, ClusterGRPCServer, and apiserver.Server.
type Server struct {
	masterSvc   *master.Service
	clusterGRPC *master.ClusterGRPCServer
	apiServer   *apiserver.Server
}

// New wires all yl-master subsystems from a CompletedConfig.
func (c CompletedConfig) New() (*Server, error) {
	masterSvc, err := master.New(c.Master)
	if err != nil {
		return nil, fmt.Errorf("create master service: %w", err)
	}

	grpcCfg := c.ClusterGRPC
	grpcCfg.Service = masterSvc
	clusterGRPC, err := master.NewClusterGRPCServer(grpcCfg)
	if err != nil {
		_ = masterSvc.Close()
		return nil, fmt.Errorf("create cluster gRPC server: %w", err)
	}

	apiCfg := c.APIServer
	apiCfg.Master = masterSvc
	apiSrv, err := apiserver.New(apiCfg)
	if err != nil {
		_ = masterSvc.Close()
		return nil, fmt.Errorf("create apiserver: %w", err)
	}

	return &Server{
		masterSvc:   masterSvc,
		clusterGRPC: clusterGRPC,
		apiServer:   apiSrv,
	}, nil
}

// Run starts both ClusterService gRPC and northbound HTTP servers concurrently
// and drains both cleanly when ctx is canceled or either server exits with error.
func (s *Server) Run(ctx context.Context) error {
	defer func() { _ = s.masterSvc.Close() }()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		if err := s.clusterGRPC.Run(runCtx); err != nil {
			errCh <- fmt.Errorf("cluster gRPC server: %w", err)
			cancel()
		}
	}()

	go func() {
		defer wg.Done()
		if err := s.apiServer.Run(runCtx); err != nil {
			errCh <- fmt.Errorf("northbound apiserver: %w", err)
			cancel()
		}
	}()

	wg.Wait()
	close(errCh)

	var errs []error
	for err := range errCh {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
