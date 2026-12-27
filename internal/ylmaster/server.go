// Package ylmaster assembles and runs the yl-master control plane daemon by
// composing internal/master (ClusterService gRPC + NodeRegistry + ClientPool)
// and internal/apiserver (northbound HTTP/E2B/MCP gateway) onto pkg/server.
package ylmaster

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/pkg/options"
	pkgserver "github.com/loitder/yuling/pkg/server"
)

var _ apiserver.MasterService = (*master.Service)(nil)

// Config holds the runtime configuration required to assemble yl-master.
type Config struct {
	HTTPOptions        *options.InsecureServingOptions
	ClusterGRPCOptions *options.GRPCOptions
	Master             master.Config
}

// Server coordinates master.Service with the northbound HTTP and ClusterService gRPC servers.
type Server struct {
	masterSvc *master.Service
	httpSrv   *pkgserver.HTTPServer
	grpcSrv   *pkgserver.GRPCServer
}

// NewServer wires all yl-master subsystems and transport servers from Config.
func (c *Config) NewServer() (_ *Server, err error) {
	masterSvc, err := master.New(c.Master)
	if err != nil {
		return nil, fmt.Errorf("create master service: %w", err)
	}
	defer func() {
		if err != nil {
			_ = masterSvc.Close()
		}
	}()

	httpHandler, err := apiserver.NewHandler(masterSvc)
	if err != nil {
		return nil, fmt.Errorf("create northbound HTTP handler: %w", err)
	}
	httpSrv, err := pkgserver.NewHTTPServer(c.HTTPOptions, httpHandler)
	if err != nil {
		return nil, fmt.Errorf("create northbound HTTP server: %w", err)
	}

	clusterHandler, err := master.NewClusterGRPCHandler(masterSvc)
	if err != nil {
		return nil, fmt.Errorf("create cluster gRPC handler: %w", err)
	}
	grpcSrv, err := pkgserver.NewGRPCServer(c.ClusterGRPCOptions, nil, func(reg grpc.ServiceRegistrar) {
		masterv1.RegisterClusterServiceServer(reg, clusterHandler)
	})
	if err != nil {
		return nil, fmt.Errorf("create cluster gRPC server: %w", err)
	}

	return &Server{
		masterSvc: masterSvc,
		httpSrv:   httpSrv,
		grpcSrv:   grpcSrv,
	}, nil
}

// Run serves northbound HTTP and ClusterService gRPC concurrently until ctx is
// canceled or either server exits, then drains both.
func (s *Server) Run(ctx context.Context) error {
	defer func() { _ = s.masterSvc.Close() }()
	return pkgserver.Serve(ctx, s.httpSrv, s.grpcSrv)
}
