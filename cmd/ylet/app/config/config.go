// Package config defines the runtime configuration and server assembly lifecycle
// (Config -> CompletedConfig -> Server) for the Go ylet compute node daemon.
package config

import (
	"context"
	"fmt"
	"log"
	"sync"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet"
)

// Config holds the runtime configuration required to assemble the ylet daemon.
type Config struct {
	Server            ylet.Config
	SkipPreflight     bool
	MasterEndpoint    string
	NodeID            string
	AdvertiseEndpoint string
}

type completedConfig struct {
	*Config
}

// CompletedConfig guarantees Config.Complete has been called before constructing a Server.
type CompletedConfig struct {
	*completedConfig
}

// Complete fills any unset runtime defaults and returns a CompletedConfig.
func (c *Config) Complete() CompletedConfig {
	cfg := *c
	if cfg.Server.ListenEndpoint == "" {
		cfg.Server.ListenEndpoint = nodeclient.DefaultEndpoint
	}
	if cfg.Server.DataDir == "" {
		cfg.Server.DataDir = ylet.DefaultDataDir
	}
	if cfg.Server.ShutdownTimeout <= 0 {
		cfg.Server.ShutdownTimeout = ylet.DefaultShutdownTimeout
	}
	if cfg.AdvertiseEndpoint == "" {
		cfg.AdvertiseEndpoint = cfg.Server.ListenEndpoint
	}
	return CompletedConfig{&completedConfig{Config: &cfg}}
}

// Server coordinates the ylet Node API v1 gRPC server and optional ClusterService registrar.
type Server struct {
	cfg     *Config
	nodeSrv *ylet.Server
	reg     *ylet.Registrar
}

// NewServer wires ylet subsystems from a CompletedConfig.
func (c CompletedConfig) NewServer() (*Server, error) {
	nodeSrv, err := ylet.New(c.Server)
	if err != nil {
		return nil, fmt.Errorf("create ylet server: %w", err)
	}

	var reg *ylet.Registrar
	if c.MasterEndpoint != "" {
		reg, err = ylet.NewRegistrar(ylet.RegistrarConfig{
			MasterEndpoint:    c.MasterEndpoint,
			NodeID:            c.NodeID,
			AdvertiseEndpoint: c.AdvertiseEndpoint,
			DataDir:           c.Server.DataDir,
			Snapshot: func(snapCtx context.Context) ylet.NodeSnapshot {
				rep := nodeSrv.RunDoctorReport(snapCtx)
				return ylet.NodeSnapshot{
					OS:              rep.GetOs(),
					Arch:            rep.GetArch(),
					Healthy:         nodeclient.IsDoctorHealthy(rep),
					ActiveSandboxes: 0,
				}
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create master registrar: %w", err)
		}
	}

	return &Server{
		cfg:     c.Config,
		nodeSrv: nodeSrv,
		reg:     reg,
	}, nil
}

// Run executes host/runtime preflight probes, starts optional master registration,
// and serves Node API v1 gRPC until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	if s.reg != nil {
		defer func() { _ = s.reg.Close() }()
	}

	report := s.nodeSrv.RunDoctorReport(ctx)
	for _, item := range report.GetChecks() {
		log.Printf("preflight [%s] %-16s %s", badge(item.GetStatus()), item.GetName(), item.GetDetail())
	}
	if !s.cfg.SkipPreflight && !nodeclient.IsDoctorHealthy(report) {
		return fmt.Errorf(
			"host/runtime preflight checks failed against %s; fix readiness issues or pass --skip-preflight",
			s.cfg.Server.DataDir,
		)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var regWG sync.WaitGroup
	if s.reg != nil {
		regWG.Add(1)
		go func() {
			defer regWG.Done()
			s.reg.Run(runCtx)
		}()
	}

	serveErr := s.nodeSrv.Run(runCtx)
	cancel()
	regWG.Wait()
	return serveErr
}

func badge(status nodev1.CheckStatus) string {
	switch status {
	case nodev1.CheckStatus_CHECK_STATUS_PASS:
		return "PASS"
	case nodev1.CheckStatus_CHECK_STATUS_WARN:
		return "WARN"
	case nodev1.CheckStatus_CHECK_STATUS_FAIL:
		return "FAIL"
	default:
		return "UNKN"
	}
}
