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
	"github.com/loitder/yuling/internal/shimclient"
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
	doctor        *doctor
	skipPreflight bool
	grpcSrv       *pkgserver.GRPCServer
	reg           *Registrar
}

// NewServer assembles a ylet Server from Config.
func (c *Config) NewServer() (*Server, error) {
	if c.GRPCOptions == nil {
		return nil, errors.New("ylet: GRPCOptions must not be nil")
	}

	host, shim, err := newShimProbers(c.ShimExtSocket, c.ShimBinary)
	if err != nil {
		return nil, err
	}
	d := &doctor{
		dataDir:    c.DataDir,
		host:       host,
		containerd: NewContainerdClientProber(c.ContainerdSocket),
		shim:       shim,
	}

	grpcSrv, err := pkgserver.NewGRPCServer(c.GRPCOptions, nil, func(reg grpc.ServiceRegistrar) {
		nodev1.RegisterNodeServiceServer(reg, &nodeHandler{doctor: d})
	})
	if err != nil {
		return nil, fmt.Errorf("create Node API v1 gRPC server: %w", err)
	}

	s := &Server{doctor: d, skipPreflight: c.SkipPreflight, grpcSrv: grpcSrv}

	if c.MasterEndpoint != "" {
		advertise := c.AdvertiseEndpoint
		if advertise == "" {
			advertise = listenEndpoint(c.GRPCOptions)
		}
		s.reg, err = NewRegistrar(RegistrarConfig{
			MasterEndpoint:    c.MasterEndpoint,
			NodeID:            c.NodeID,
			AdvertiseEndpoint: advertise,
			DataDir:           c.DataDir,
			Snapshot: func(ctx context.Context) NodeSnapshot {
				rep := d.Report(ctx)
				return NodeSnapshot{
					OS:      rep.GetOs(),
					Arch:    rep.GetArch(),
					Healthy: nodeclient.IsDoctorHealthy(rep),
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

	report := s.doctor.Report(ctx)
	for _, item := range report.GetChecks() {
		slog.Info("preflight check", "status", checkStatusBadge(item.GetStatus()), "check", item.GetName(), "detail", item.GetDetail())
	}
	if !s.skipPreflight && !nodeclient.IsDoctorHealthy(report) {
		return fmt.Errorf(
			"host/runtime preflight checks failed against %s; fix readiness issues or pass --node.skip-preflight",
			s.doctor.dataDir,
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

// newShimProbers prefers the live yl-shim ttrpc socket and falls back to
// executing the shim binary.
func newShimProbers(extSocket, binary string) (HostProber, ShimProber, error) {
	if extSocket == "" {
		p := NewExecShimProber(binary)
		return p, p, nil
	}
	sc, err := shimclient.New(extSocket)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid runtime.shim-ext-socket: %w", err)
	}
	p, err := NewTTRPCProber(sc)
	if err != nil {
		return nil, nil, err
	}
	return p, p, nil
}

// listenEndpoint returns the dial endpoint for a Node API v1 listener.
func listenEndpoint(o *options.GRPCOptions) string {
	if o.Network == "unix" {
		return "unix://" + o.Addr
	}
	return o.Addr
}
