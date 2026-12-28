// Package ylmaster assembles and runs the yl-master control plane daemon by
// wiring the store -> biz -> handler/{http,grpc} layers onto pkg/server.
package ylmaster

import (
	"context"
	"fmt"
	"sync"

	"google.golang.org/grpc"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/ylmaster/biz"
	grpchandler "github.com/loitder/yuling/internal/ylmaster/handler/grpc"
	httphandler "github.com/loitder/yuling/internal/ylmaster/handler/http"
	"github.com/loitder/yuling/internal/ylmaster/store"
	"github.com/loitder/yuling/internal/ylmaster/store/memory"
	"github.com/loitder/yuling/pkg/grpcx"
	"github.com/loitder/yuling/pkg/options"
	pkgserver "github.com/loitder/yuling/pkg/server"
)

// Config holds the runtime configuration required to assemble yl-master.
type Config struct {
	HTTPOptions        *options.InsecureServingOptions
	ClusterGRPCOptions *options.GRPCOptions
	Store              store.IStore // optional; defaults to in-memory store
	Biz                biz.Config
}

// Server coordinates the business layer with northbound HTTP and ClusterService gRPC servers.
type Server struct {
	biz     biz.IBiz
	httpSrv *pkgserver.HTTPServer
	grpcSrv *pkgserver.GRPCServer
}

// NewServer wires yl-master layers (store -> biz -> handler/{http,grpc}) onto pkg/server.
func (c *Config) NewServer() (_ *Server, err error) {
	ds := c.Store
	if ds == nil {
		leaseTTL := c.Biz.NodeLeaseTTL
		if leaseTTL <= 0 {
			leaseTTL = biz.DefaultNodeLeaseTTL
		}
		ds = memory.NewStore(leaseTTL)
	}

	b, err := biz.NewBiz(ds, c.Biz)
	if err != nil {
		return nil, fmt.Errorf("create master biz: %w", err)
	}
	defer func() {
		if err != nil {
			_ = b.Close()
		}
	}()

	httpHandler, err := httphandler.NewHandler(b)
	if err != nil {
		return nil, fmt.Errorf("create northbound HTTP handler: %w", err)
	}
	httpSrv := pkgserver.NewHTTPServer(c.HTTPOptions, httpHandler)

	clusterHandler, err := grpchandler.NewHandler(b)
	if err != nil {
		return nil, fmt.Errorf("create cluster gRPC handler: %w", err)
	}
	grpcSrv, err := pkgserver.NewGRPCServer(c.ClusterGRPCOptions, grpcx.DefaultServerOptions(), func(reg grpc.ServiceRegistrar) {
		masterv1.RegisterClusterServiceServer(reg, clusterHandler)
	})
	if err != nil {
		return nil, fmt.Errorf("create cluster gRPC server: %w", err)
	}

	return &Server{
		biz:     b,
		httpSrv: httpSrv,
		grpcSrv: grpcSrv,
	}, nil
}

// Run serves northbound HTTP and ClusterService gRPC concurrently until ctx is
// canceled, then drains both servers gracefully.
func (s *Server) Run(ctx context.Context) error {
	defer func() { _ = s.biz.Close() }()

	go s.httpSrv.RunOrDie()
	go s.grpcSrv.RunOrDie()

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), pkgserver.DefaultShutdownTimeout)
	defer cancel()

	var wg sync.WaitGroup
	for _, srv := range []pkgserver.Server{s.grpcSrv, s.httpSrv} {
		wg.Add(1)
		go func(child pkgserver.Server) {
			defer wg.Done()
			child.GracefulStop(shutdownCtx)
		}(srv)
	}
	wg.Wait()
	return nil
}
