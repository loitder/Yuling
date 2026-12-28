// Package ylet assembles and runs the Go compute node agent daemon (aligned
// with Cubelet) by wiring runtime -> biz -> handler/grpc + registrar onto pkg/server.
package ylet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"google.golang.org/grpc"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet/biz"
	grpchandler "github.com/loitder/yuling/internal/ylet/handler/grpc"
	"github.com/loitder/yuling/internal/ylet/registrar"
	"github.com/loitder/yuling/internal/ylet/runtime"
	"github.com/loitder/yuling/pkg/grpcx"
	"github.com/loitder/yuling/pkg/options"
	pkgserver "github.com/loitder/yuling/pkg/server"
)

// Config holds the runtime configuration for the ylet compute node daemon.
type Config struct {
	GRPCOptions *options.GRPCOptions

	NodeID            string
	AdvertiseEndpoint string // defaults to GRPCOptions.Addr
	DataDir           string
	SkipPreflight     bool

	MasterEndpoint string // optional; enables ClusterService registration

	ContainerdSocket string
	ShimBinary       string
	ShimExtSocket    string // optional; preferred over ShimBinary when set
}

// Server runs the Node API v1 gRPC server and optional master registrar.
type Server struct {
	biz     biz.IBiz
	grpcSrv *pkgserver.GRPCServer
	reg     *registrar.Registrar
}

// NewServer runs preflight checks and wires ylet layers (runtime -> biz ->
// handler/grpc + registrar) onto pkg/server. Because NewGRPCServer binds the
// TCP listener before returning, Run can immediately start master registration
// without racing listener creation.
func (c *Config) NewServer(ctx context.Context) (_ *Server, err error) {
	if c.GRPCOptions == nil {
		return nil, errors.New("ylet: GRPCOptions must not be nil")
	}

	hostProber, shimProber, err := runtime.NewShimProbers(c.ShimExtSocket, c.ShimBinary)
	if err != nil {
		return nil, err
	}
	ctrdProber := runtime.NewContainerdClientProber(c.ContainerdSocket)

	b, err := biz.NewBiz(c.DataDir, hostProber, ctrdProber, shimProber)
	if err != nil {
		return nil, fmt.Errorf("create ylet biz: %w", err)
	}

	report := b.Node().Doctor(ctx)
	for _, item := range report.GetChecks() {
		slog.Info("preflight check", "status", nodeclient.CheckStatusBadge(item.GetStatus()), "check", item.GetName(), "detail", item.GetDetail())
	}
	if !c.SkipPreflight && !nodeclient.IsDoctorHealthy(report) {
		return nil, fmt.Errorf(
			"host/runtime preflight checks failed against %s; fix readiness issues or pass --node.skip-preflight",
			b.Node().DataDir(),
		)
	}

	var reg *registrar.Registrar
	if c.MasterEndpoint != "" {
		advertise := c.AdvertiseEndpoint
		if advertise == "" {
			advertise = c.GRPCOptions.Addr
		}
		reg, err = registrar.New(registrar.Config{
			MasterEndpoint:    c.MasterEndpoint,
			NodeID:            c.NodeID,
			AdvertiseEndpoint: advertise,
			DataDir:           c.DataDir,
			Snapshot: func(snapCtx context.Context) registrar.NodeSnapshot {
				info := b.Node().Info(snapCtx)
				return registrar.NodeSnapshot{
					OS:              info.GetOs(),
					Arch:            info.GetArch(),
					Healthy:         info.GetHealthy(),
					ActiveSandboxes: info.GetActiveSandboxes(),
				}
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create master registrar: %w", err)
		}
		defer func() {
			if err != nil {
				_ = reg.Close()
			}
		}()
	}

	nodeHandler, err := grpchandler.NewHandler(b)
	if err != nil {
		return nil, fmt.Errorf("create Node API v1 gRPC handler: %w", err)
	}
	grpcSrv, err := pkgserver.NewGRPCServer(c.GRPCOptions, grpcx.DefaultServerOptions(), func(reg grpc.ServiceRegistrar) {
		nodev1.RegisterNodeServiceServer(reg, nodeHandler)
	})
	if err != nil {
		return nil, fmt.Errorf("create Node API v1 gRPC server: %w", err)
	}

	return &Server{
		biz:     b,
		grpcSrv: grpcSrv,
		reg:     reg,
	}, nil
}

// Run serves Node API v1 gRPC and optional master registration until ctx is
// canceled, then deregisters and drains active RPCs gracefully.
func (s *Server) Run(ctx context.Context) error {
	if s.reg != nil {
		defer func() { _ = s.reg.Close() }()
	}

	go s.grpcSrv.RunOrDie()

	var regWG sync.WaitGroup
	if s.reg != nil {
		regWG.Add(1)
		go func() {
			defer regWG.Done()
			s.reg.Run(ctx)
		}()
	}

	<-ctx.Done()

	// Wait for best-effort DeregisterNode before draining gRPC so any final
	// control-plane requests complete cleanly.
	regWG.Wait()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), pkgserver.DefaultShutdownTimeout)
	defer cancel()
	s.grpcSrv.GracefulStop(shutdownCtx)
	return nil
}
