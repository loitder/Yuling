// Package registrar manages active compute node registration, periodic lease
// heartbeats, automatic re-registration, and graceful deregistration with yl-master.
package registrar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet/runtime"
	"github.com/loitder/yuling/pkg/version"
)

// Default registrar timing constants.
const (
	DefaultRetryInterval     = 2 * time.Second
	DefaultRPCTimeout        = 5 * time.Second
	DefaultDeregisterTimeout = 2 * time.Second
)

// NodeSnapshot captures live node identity and health reported on registration and heartbeats.
type NodeSnapshot struct {
	OS              string
	Arch            string
	Healthy         bool
	ActiveSandboxes uint32
}

// Config configures a ylet-to-yl-master ClusterService registrar.
type Config struct {
	MasterEndpoint    string
	NodeID            string
	AdvertiseEndpoint string
	DataDir           string
	MaxSandboxes      uint32
	Labels            map[string]string
	Snapshot          func(ctx context.Context) NodeSnapshot
	RetryInterval     time.Duration
	RPCTimeout        time.Duration
}

// Registrar actively registers a ylet compute node with yl-master, maintains
// periodic lease heartbeats, automatically re-registers if yl-master restarts,
// and gracefully deregisters on shutdown.
type Registrar struct {
	cfg            Config
	masterEndpoint string
	conn           *grpc.ClientConn
	rpc            masterv1.ClusterServiceClient
}

// New constructs a Registrar connected to cfg.MasterEndpoint.
func New(cfg Config) (*Registrar, error) {
	normalized, target, err := nodeclient.ParseEndpoint(cfg.MasterEndpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid master endpoint: %w", err)
	}
	cfg.AdvertiseEndpoint = strings.TrimSpace(cfg.AdvertiseEndpoint)
	if cfg.AdvertiseEndpoint == "" {
		return nil, errors.New("registrar: AdvertiseEndpoint must not be empty")
	}
	if cfg.Snapshot == nil {
		return nil, errors.New("registrar: Snapshot callback must not be nil")
	}
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	if cfg.NodeID == "" {
		host, hostErr := os.Hostname()
		if hostErr != nil || strings.TrimSpace(host) == "" {
			cfg.NodeID = "ylet-node"
		} else {
			cfg.NodeID = strings.TrimSpace(host)
		}
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = DefaultRetryInterval
	}
	if cfg.RPCTimeout <= 0 {
		cfg.RPCTimeout = DefaultRPCTimeout
	}

	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("create cluster gRPC client for %q: %w", normalized, err)
	}

	return &Registrar{
		cfg:            cfg,
		masterEndpoint: normalized,
		conn:           conn,
		rpc:            masterv1.NewClusterServiceClient(conn),
	}, nil
}

// Close closes the underlying gRPC connection to yl-master.
func (r *Registrar) Close() error {
	if r == nil || r.conn == nil {
		return nil
	}
	return r.conn.Close()
}

// Run executes the registration and heartbeat loop until ctx is canceled, then
// sends a best-effort DeregisterNode RPC before returning.
func (r *Registrar) Run(ctx context.Context) {
	registered := false
	interval := r.cfg.RetryInterval

	for {
		if !registered {
			nextInterval, err := r.registerOnce(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn(
					"registrar failed to register node; retrying",
					"node_id", r.cfg.NodeID,
					"master", r.masterEndpoint,
					"retry_in", r.cfg.RetryInterval,
					"err", err,
				)
				if !sleepContext(ctx, r.cfg.RetryInterval) {
					return
				}
				continue
			}
			registered = true
			interval = nextInterval
			slog.Info(
				"registrar registered node",
				"node_id", r.cfg.NodeID,
				"advertise", r.cfg.AdvertiseEndpoint,
				"master", r.masterEndpoint,
				"heartbeat", interval,
			)
		}

		if !sleepContext(ctx, interval) {
			r.deregisterBestEffort("ylet graceful shutdown")
			return
		}

		nextInterval, reregister, err := r.heartbeatOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				r.deregisterBestEffort("ylet graceful shutdown")
				return
			}
			slog.Warn(
				"registrar heartbeat failed",
				"node_id", r.cfg.NodeID,
				"master", r.masterEndpoint,
				"err", err,
			)
			continue
		}
		if reregister {
			slog.Info("registrar re-registration requested by master", "node_id", r.cfg.NodeID, "master", r.masterEndpoint)
			registered = false
			continue
		}
		if nextInterval > 0 {
			interval = nextInterval
		}
	}
}

func (r *Registrar) registerOnce(ctx context.Context) (time.Duration, error) {
	callCtx, cancel := context.WithTimeout(ctx, r.cfg.RPCTimeout)
	defer cancel()

	snap := r.cfg.Snapshot(callCtx)
	if snap.OS == "" || snap.Arch == "" {
		fallbackOS, fallbackArch := runtime.HostOSArch()
		if snap.OS == "" {
			snap.OS = fallbackOS
		}
		if snap.Arch == "" {
			snap.Arch = fallbackArch
		}
	}

	resp, err := r.rpc.RegisterNode(callCtx, &masterv1.RegisterNodeRequest{
		Node: &masterv1.NodeRegistration{
			NodeId:            r.cfg.NodeID,
			AdvertiseEndpoint: r.cfg.AdvertiseEndpoint,
			NodeVersion:       version.Short(),
			Os:                snap.OS,
			Arch:              snap.Arch,
			DataDir:           r.cfg.DataDir,
			Labels:            r.cfg.Labels,
			MaxSandboxes:      r.cfg.MaxSandboxes,
		},
		Healthy:         snap.Healthy,
		ActiveSandboxes: snap.ActiveSandboxes,
	})
	if err != nil {
		return 0, err
	}
	return clampHeartbeatInterval(resp.GetHeartbeatIntervalSeconds()), nil
}

func (r *Registrar) heartbeatOnce(ctx context.Context) (time.Duration, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, r.cfg.RPCTimeout)
	defer cancel()

	snap := r.cfg.Snapshot(callCtx)
	resp, err := r.rpc.Heartbeat(callCtx, &masterv1.HeartbeatRequest{
		NodeId:            r.cfg.NodeID,
		Healthy:           snap.Healthy,
		ActiveSandboxes:   snap.ActiveSandboxes,
		AdvertiseEndpoint: r.cfg.AdvertiseEndpoint,
	})
	if err != nil {
		return 0, false, err
	}
	return clampHeartbeatInterval(resp.GetNextHeartbeatSeconds()), resp.GetReregisterRequired(), nil
}

func (r *Registrar) deregisterBestEffort(reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultDeregisterTimeout)
	defer cancel()

	if _, err := r.rpc.DeregisterNode(ctx, &masterv1.DeregisterNodeRequest{
		NodeId: r.cfg.NodeID,
		Reason: reason,
	}); err != nil {
		slog.Warn("registrar failed to deregister node", "node_id", r.cfg.NodeID, "master", r.masterEndpoint, "err", err)
		return
	}
	slog.Info("registrar deregistered node", "node_id", r.cfg.NodeID, "master", r.masterEndpoint)
}

func clampHeartbeatInterval(secs uint32) time.Duration {
	if secs == 0 {
		return 5 * time.Second
	}
	return time.Duration(secs) * time.Second
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
