// Package options defines CLI flags and configuration builders for yl-master.
package options

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/pkg/app"
)

// ServerOptions holds all command-line flags for the yl-master daemon.
type ServerOptions struct {
	ListenAddr        string
	ClusterGRPCListen string
	HeartbeatInterval time.Duration
	NodeLeaseTTL      time.Duration
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
}

// RuntimeConfig holds validated settings required to assemble yl-master.
type RuntimeConfig struct {
	ListenAddr        string
	ClusterGRPCListen string
	HeartbeatInterval time.Duration
	NodeLeaseTTL      time.Duration
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
}

// Ensure ServerOptions implements app.NamedFlagSetOptions and app.OptionsCompleter.
var (
	_ app.NamedFlagSetOptions = (*ServerOptions)(nil)
	_ app.OptionsCompleter    = (*ServerOptions)(nil)
)

// NewServerOptions returns a ServerOptions instance populated with defaults.
func NewServerOptions() *ServerOptions {
	return &ServerOptions{
		ListenAddr:        apiserver.DefaultAddr,
		ClusterGRPCListen: master.DefaultClusterGRPCAddr,
		HeartbeatInterval: master.DefaultHeartbeatInterval,
		NodeLeaseTTL:      master.DefaultNodeLeaseTTL,
		ReadHeaderTimeout: apiserver.DefaultReadHeaderTimeout,
		ShutdownTimeout:   apiserver.DefaultShutdownTimeout,
	}
}

// Flags returns named flag sets grouped by subsystem for yl-master.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	httpFS := fss.FlagSet("HTTP")
	httpFS.StringVar(&o.ListenAddr, "listen", o.ListenAddr, "Northbound HTTP/MCP listen address")
	httpFS.DurationVar(&o.ReadHeaderTimeout, "http-read-header-timeout", o.ReadHeaderTimeout, "HTTP read header timeout")
	httpFS.DurationVar(&o.ShutdownTimeout, "http-shutdown-timeout", o.ShutdownTimeout, "Graceful shutdown timeout")

	clusterFS := fss.FlagSet("Cluster")
	clusterFS.StringVar(&o.ClusterGRPCListen, "grpc-listen", o.ClusterGRPCListen, "Internal ClusterService gRPC listen endpoint for ylet registration/heartbeats (host:port or unix:///...)")
	clusterFS.DurationVar(&o.HeartbeatInterval, "heartbeat-interval", o.HeartbeatInterval, "Heartbeat interval advertised to joining ylet nodes")
	clusterFS.DurationVar(&o.NodeLeaseTTL, "node-lease-ttl", o.NodeLeaseTTL, "Lease expiration window before a silent ylet node is marked down")

	return fss
}

// Complete normalizes parsed option values before validation.
func (o *ServerOptions) Complete() error {
	o.ListenAddr = strings.TrimSpace(o.ListenAddr)
	o.ClusterGRPCListen = strings.TrimSpace(o.ClusterGRPCListen)
	return nil
}

// Validate checks that all configured server options are valid.
func (o *ServerOptions) Validate() error {
	var errs []error

	if _, _, err := net.SplitHostPort(o.ListenAddr); err != nil {
		errs = append(errs, fmt.Errorf("invalid --listen address %q: %w", o.ListenAddr, err))
	}
	if o.ClusterGRPCListen == "" {
		errs = append(errs, errors.New("--grpc-listen must not be empty"))
	}
	if o.HeartbeatInterval <= 0 {
		errs = append(errs, errors.New("--heartbeat-interval must be positive"))
	}
	if o.NodeLeaseTTL <= 0 {
		errs = append(errs, errors.New("--node-lease-ttl must be positive"))
	}
	if o.HeartbeatInterval > 0 && o.NodeLeaseTTL > 0 && o.NodeLeaseTTL <= o.HeartbeatInterval {
		errs = append(errs, fmt.Errorf("--node-lease-ttl (%s) must exceed --heartbeat-interval (%s)", o.NodeLeaseTTL, o.HeartbeatInterval))
	}
	if o.ReadHeaderTimeout <= 0 {
		errs = append(errs, errors.New("--http-read-header-timeout must be positive"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--http-shutdown-timeout must be positive"))
	}

	return errors.Join(errs...)
}

// Config builds a RuntimeConfig from the validated ServerOptions.
func (o *ServerOptions) Config() (*RuntimeConfig, error) {
	return &RuntimeConfig{
		ListenAddr:        o.ListenAddr,
		ClusterGRPCListen: o.ClusterGRPCListen,
		HeartbeatInterval: o.HeartbeatInterval,
		NodeLeaseTTL:      o.NodeLeaseTTL,
		ReadHeaderTimeout: o.ReadHeaderTimeout,
		ShutdownTimeout:   o.ShutdownTimeout,
	}, nil
}
