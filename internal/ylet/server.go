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
	AdvertiseEndpoint string // defaults to the Node API v1 listen endpoint
	DataDir           string
	SkipPreflight     bool

	MasterEndpoint string // optional; enables ClusterService registration

	ContainerdSocket string
	ShimBinary       string
	ShimExtSocket    string // optional; preferred over ShimBinary when set
}

// Server runs the Node API v1 gRPC server, preflight checks, and optional
// master registration.
type Server struct {
	biz           biz.IBiz
	skipPreflight bool
	grpcSrv       *pkgserver.GRPCServer
	reg           *registrar.Registrar
}

// NewServer wires ylet layers (runtime -> biz -> handler/grpc + registrar) onto pkg/server.
func (c *Config) NewServer() (*Server, error) {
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

	s := &Server{
		biz:           b,
		skipPreflight: c.SkipPreflight,
		grpcSrv:       grpcSrv,
	}

	if c.MasterEndpoint != "" {
		advertise := c.AdvertiseEndpoint
		if advertise == "" {
			advertise = listenEndpoint(c.GRPCOptions)
		}
		s.reg, err = registrar.New(registrar.Config{
			MasterEndpoint:    c.MasterEndpoint,
			NodeID:            c.NodeID,
			AdvertiseEndpoint: advertise,
			DataDir:           c.DataDir,
			Snapshot: func(ctx context.Context) registrar.NodeSnapshot {
				info := b.Node().Info(ctx)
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
	}

	return s, nil
}

// Run executes preflight checks, binds the Node API v1 listener, starts
// optional master registration, and serves until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	if s.reg != nil {
		defer func() { _ = s.reg.Close() }()
	}

	report := s.biz.Node().Doctor(ctx)
	for _, item := range report.GetChecks() {
		slog.Info("preflight check", "status", nodeclient.CheckStatusBadge(item.GetStatus()), "check", item.GetName(), "detail", item.GetDetail())
	}
	if !s.skipPreflight && !nodeclient.IsDoctorHealthy(report) {
		return fmt.Errorf(
			"host/runtime preflight checks failed against %s; fix readiness issues or pass --node.skip-preflight",
			s.biz.Node().DataDir(),
		)
	}

	// Bind before registering so yl-master's immediate callbacks (e.g.
	// RunNodeDoctor) never race socket creation.
	if _, err := s.grpcSrv.Listen(); err != nil {
		return fmt.Errorf("listen Node API v1: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	if s.reg != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.reg.Run(runCtx)
		}()
	}

	err := pkgserver.Serve(runCtx, s.grpcSrv)
	cancel()
	wg.Wait()
	return err
}

// listenEndpoint returns the dial endpoint for a Node API v1 listener.
func listenEndpoint(o *options.GRPCOptions) string {
	if o.Network == "unix" {
		return "unix://" + o.Addr
	}
	return o.Addr
}
