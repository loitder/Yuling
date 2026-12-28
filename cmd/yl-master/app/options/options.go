// Package options defines categorized CLI/YAML option groups for yl-master and
// translates validated flags into an internal/ylmaster.Config.
package options

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/internal/ylmaster"
	masterbiz "github.com/loitder/yuling/internal/ylmaster/biz"
	"github.com/loitder/yuling/pkg/app"
	pkgoptions "github.com/loitder/yuling/pkg/options"
)

// Default listen addresses for yl-master.
const (
	DefaultHTTPAddr        = "127.0.0.1:8080"
	DefaultClusterGRPCAddr = "127.0.0.1:9080"
)

var _ pkgoptions.IOptions = (*LeaseOptions)(nil)

// LeaseOptions configures compute node heartbeat cadence and lease expiration.
type LeaseOptions struct {
	HeartbeatInterval time.Duration `json:"heartbeat-interval" mapstructure:"heartbeat-interval"`
	NodeLeaseTTL      time.Duration `json:"node-lease-ttl" mapstructure:"node-lease-ttl"`
}

// NewLeaseOptions returns LeaseOptions populated with cluster defaults.
func NewLeaseOptions() *LeaseOptions {
	return &LeaseOptions{
		HeartbeatInterval: masterbiz.DefaultHeartbeatInterval,
		NodeLeaseTTL:      masterbiz.DefaultNodeLeaseTTL,
	}
}

// AddFlags binds dotted cluster lease flags onto fs using fullPrefix.
func (o *LeaseOptions) AddFlags(fs *pflag.FlagSet, fullPrefix string) {
	fs.DurationVar(&o.HeartbeatInterval, fullPrefix+".heartbeat-interval", o.HeartbeatInterval, "Heartbeat interval advertised to joining ylet nodes.")
	fs.DurationVar(&o.NodeLeaseTTL, fullPrefix+".node-lease-ttl", o.NodeLeaseTTL, "Lease expiration window before a silent ylet node is marked down.")
}

// Validate ensures heartbeat and lease durations are positive and ordered.
func (o *LeaseOptions) Validate() []error {
	var errs []error
	if o.HeartbeatInterval <= 0 {
		errs = append(errs, errors.New("heartbeat-interval must be positive"))
	}
	if o.NodeLeaseTTL <= 0 {
		errs = append(errs, errors.New("node-lease-ttl must be positive"))
	}
	if o.HeartbeatInterval > 0 && o.NodeLeaseTTL > 0 && o.NodeLeaseTTL <= o.HeartbeatInterval {
		errs = append(errs, fmt.Errorf("node-lease-ttl (%s) must exceed heartbeat-interval (%s)", o.NodeLeaseTTL, o.HeartbeatInterval))
	}
	return errs
}

// ServerOptions aggregates subsystem option structs for the yl-master daemon.
type ServerOptions struct {
	HTTP        *pkgoptions.InsecureServingOptions `json:"http" mapstructure:"http"`
	ClusterGRPC *pkgoptions.GRPCOptions            `json:"cluster-grpc" mapstructure:"cluster-grpc"`
	Lease       *LeaseOptions                      `json:"lease" mapstructure:"lease"`
}

var _ app.NamedFlagSetOptions = (*ServerOptions)(nil)

// NewServerOptions returns a ServerOptions instance populated with subsystem defaults.
func NewServerOptions() *ServerOptions {
	httpOpts := pkgoptions.NewInsecureServingOptions()
	httpOpts.Addr = DefaultHTTPAddr

	clusterGRPCOpts := pkgoptions.NewGRPCOptions()
	clusterGRPCOpts.Addr = DefaultClusterGRPCAddr

	return &ServerOptions{
		HTTP:        httpOpts,
		ClusterGRPC: clusterGRPCOpts,
		Lease:       NewLeaseOptions(),
	}
}

// Flags returns named flag sets grouped by subsystem for yl-master.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	o.HTTP.AddFlags(fss.FlagSet("HTTP"), "http")
	clusterFS := fss.FlagSet("Cluster")
	o.ClusterGRPC.AddFlags(clusterFS, "cluster-grpc")
	o.Lease.AddFlags(clusterFS, "lease")

	return fss
}

// Validate checks all subsystem options and returns aggregated errors.
func (o *ServerOptions) Validate() error {
	var errs []error
	errs = append(errs, o.HTTP.Validate()...)
	errs = append(errs, o.ClusterGRPC.Validate()...)
	errs = append(errs, o.Lease.Validate()...)
	return errors.Join(errs...)
}

// Config converts validated CLI/YAML options into a runtime ylmaster.Config.
func (o *ServerOptions) Config() (*ylmaster.Config, error) {
	return &ylmaster.Config{
		HTTPOptions:        o.HTTP,
		ClusterGRPCOptions: o.ClusterGRPC,
		Biz: masterbiz.Config{
			HeartbeatInterval: o.Lease.HeartbeatInterval,
			NodeLeaseTTL:      o.Lease.NodeLeaseTTL,
		},
	}, nil
}
