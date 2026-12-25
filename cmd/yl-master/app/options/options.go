// Package options defines categorized CLI/YAML option groups for yl-master and
// translates validated flags into an internal/ylmaster.Config.
package options

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/internal/ylmaster"
	"github.com/loitder/yuling/pkg/app"
	pkgoptions "github.com/loitder/yuling/pkg/options"
)

// LeaseOptions configures compute node heartbeat cadence and lease expiration.
type LeaseOptions struct {
	HeartbeatInterval time.Duration `mapstructure:"heartbeat-interval"`
	NodeLeaseTTL      time.Duration `mapstructure:"node-lease-ttl"`
}

// NewLeaseOptions returns LeaseOptions populated with cluster defaults.
func NewLeaseOptions() *LeaseOptions {
	return &LeaseOptions{
		HeartbeatInterval: master.DefaultHeartbeatInterval,
		NodeLeaseTTL:      master.DefaultNodeLeaseTTL,
	}
}

// AddFlags binds dotted cluster lease flags onto fs.
func (o *LeaseOptions) AddFlags(fs *pflag.FlagSet) {
	fs.DurationVar(&o.HeartbeatInterval, "lease.heartbeat-interval", o.HeartbeatInterval, "Heartbeat interval advertised to joining ylet nodes")
	fs.DurationVar(&o.NodeLeaseTTL, "lease.node-lease-ttl", o.NodeLeaseTTL, "Lease expiration window before a silent ylet node is marked down")
}

// Validate ensures heartbeat and lease durations are positive and ordered.
func (o *LeaseOptions) Validate() error {
	var errs []error
	if o.HeartbeatInterval <= 0 {
		errs = append(errs, errors.New("--lease.heartbeat-interval must be positive"))
	}
	if o.NodeLeaseTTL <= 0 {
		errs = append(errs, errors.New("--lease.node-lease-ttl must be positive"))
	}
	if o.HeartbeatInterval > 0 && o.NodeLeaseTTL > 0 && o.NodeLeaseTTL <= o.HeartbeatInterval {
		errs = append(errs, fmt.Errorf("--lease.node-lease-ttl (%s) must exceed --lease.heartbeat-interval (%s)", o.NodeLeaseTTL, o.HeartbeatInterval))
	}
	return errors.Join(errs...)
}

// ServerOptions aggregates subsystem option structs for the yl-master daemon.
type ServerOptions struct {
	HTTP        *pkgoptions.HTTPOptions `mapstructure:"http"`
	ClusterGRPC *pkgoptions.GRPCOptions `mapstructure:"cluster-grpc"`
	Lease       *LeaseOptions           `mapstructure:"lease"`
}

var (
	_ app.NamedFlagSetOptions = (*ServerOptions)(nil)
	_ app.OptionsCompleter    = (*ServerOptions)(nil)
)

// NewServerOptions returns a ServerOptions instance populated with subsystem defaults.
func NewServerOptions() *ServerOptions {
	return &ServerOptions{
		HTTP: pkgoptions.NewHTTPOptions(
			apiserver.DefaultAddr,
			pkgoptions.WithHTTPListenUsage("Northbound HTTP/MCP listen address"),
		),
		ClusterGRPC: pkgoptions.NewGRPCOptions(
			master.DefaultClusterGRPCAddr,
			pkgoptions.WithGRPCPrefix("cluster-grpc"),
			pkgoptions.WithGRPCListenUsage("Internal ClusterService gRPC listen endpoint for ylet registration/heartbeats (host:port or unix:///...)"),
		),
		Lease: NewLeaseOptions(),
	}
}

// Flags returns named flag sets grouped by subsystem for yl-master.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	o.HTTP.AddFlags(fss.FlagSet("HTTP"))
	clusterFS := fss.FlagSet("Cluster")
	o.ClusterGRPC.AddFlags(clusterFS)
	o.Lease.AddFlags(clusterFS)

	return fss
}

// Complete normalizes all subsystem options prior to validation.
func (o *ServerOptions) Complete() error {
	return errors.Join(
		o.HTTP.Complete(),
		o.ClusterGRPC.Complete(),
	)
}

// Validate checks all subsystem options and returns aggregated errors.
func (o *ServerOptions) Validate() error {
	return errors.Join(
		o.HTTP.Validate(),
		o.ClusterGRPC.Validate(),
		o.Lease.Validate(),
	)
}

// Config converts validated CLI/YAML options into a runtime ylmaster.Config.
func (o *ServerOptions) Config() (*ylmaster.Config, error) {
	return &ylmaster.Config{
		APIServer: apiserver.Config{
			Addr:              o.HTTP.Addr,
			ReadHeaderTimeout: o.HTTP.ReadHeaderTimeout,
			ShutdownTimeout:   o.HTTP.ShutdownTimeout,
		},
		Master: master.Config{
			HeartbeatInterval: o.Lease.HeartbeatInterval,
			NodeLeaseTTL:      o.Lease.NodeLeaseTTL,
		},
		ClusterGRPC: master.ClusterGRPCConfig{
			ListenEndpoint:  o.ClusterGRPC.Endpoint,
			ShutdownTimeout: o.ClusterGRPC.ShutdownTimeout,
		},
	}, nil
}
