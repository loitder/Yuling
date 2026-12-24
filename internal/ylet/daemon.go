package ylet

import (
	"context"
	"fmt"
	"log"
	"sync"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
)

// DaemonConfig holds the full runtime configuration for the ylet compute node
// daemon, combining the Node API v1 gRPC server, preflight policy, and optional
// active ClusterService registration with yl-master.
type DaemonConfig struct {
	Server            Config
	SkipPreflight     bool
	MasterEndpoint    string
	NodeID            string
	AdvertiseEndpoint string
}

type completedDaemonConfig struct {
	*DaemonConfig
}

// CompletedDaemonConfig guarantees DaemonConfig.Complete was called before constructing a Daemon.
type CompletedDaemonConfig struct {
	*completedDaemonConfig
}

// Complete fills any unset daemon defaults and returns a CompletedDaemonConfig.
func (c *DaemonConfig) Complete() CompletedDaemonConfig {
	cfg := *c
	if cfg.Server.ListenEndpoint == "" {
		cfg.Server.ListenEndpoint = nodeclient.DefaultEndpoint
	}
	if cfg.Server.DataDir == "" {
		cfg.Server.DataDir = DefaultDataDir
	}
	if cfg.Server.ShutdownTimeout <= 0 {
		cfg.Server.ShutdownTimeout = DefaultShutdownTimeout
	}
	if cfg.AdvertiseEndpoint == "" {
		cfg.AdvertiseEndpoint = cfg.Server.ListenEndpoint
	}
	return CompletedDaemonConfig{&completedDaemonConfig{DaemonConfig: &cfg}}
}

// Daemon coordinates the ylet Node API v1 gRPC server and optional ClusterService registrar.
type Daemon struct {
	cfg     *DaemonConfig
	nodeSrv *Server
	reg     *Registrar
}

// New wires ylet runtime components from a CompletedDaemonConfig.
func (c CompletedDaemonConfig) New() (*Daemon, error) {
	nodeSrv, err := New(c.Server)
	if err != nil {
		return nil, fmt.Errorf("create ylet server: %w", err)
	}

	var reg *Registrar
	if c.MasterEndpoint != "" {
		reg, err = NewRegistrar(RegistrarConfig{
			MasterEndpoint:    c.MasterEndpoint,
			NodeID:            c.NodeID,
			AdvertiseEndpoint: c.AdvertiseEndpoint,
			DataDir:           c.Server.DataDir,
			Snapshot: func(snapCtx context.Context) NodeSnapshot {
				rep := nodeSrv.RunDoctorReport(snapCtx)
				return NodeSnapshot{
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

	return &Daemon{
		cfg:     c.DaemonConfig,
		nodeSrv: nodeSrv,
		reg:     reg,
	}, nil
}

// Run executes host/runtime preflight probes, starts optional master registration,
// and serves Node API v1 gRPC until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	if d.reg != nil {
		defer func() { _ = d.reg.Close() }()
	}

	report := d.nodeSrv.RunDoctorReport(ctx)
	for _, item := range report.GetChecks() {
		log.Printf("preflight [%s] %-16s %s", checkStatusBadge(item.GetStatus()), item.GetName(), item.GetDetail())
	}
	if !d.cfg.SkipPreflight && !nodeclient.IsDoctorHealthy(report) {
		return fmt.Errorf(
			"host/runtime preflight checks failed against %s; fix readiness issues or pass --skip-preflight",
			d.cfg.Server.DataDir,
		)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var regWG sync.WaitGroup
	if d.reg != nil {
		regWG.Add(1)
		go func() {
			defer regWG.Done()
			d.reg.Run(runCtx)
		}()
	}

	serveErr := d.nodeSrv.Run(runCtx)
	cancel()
	regWG.Wait()
	return serveErr
}

func checkStatusBadge(status nodev1.CheckStatus) string {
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
