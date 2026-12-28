// Package options defines categorized CLI/YAML option groups for ylet and
// translates validated flags into an internal/ylet.Config.
package options

import (
	"errors"
	"os"
	"strings"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/internal/ylet"
	yletruntime "github.com/loitder/yuling/internal/ylet/runtime"
	"github.com/loitder/yuling/pkg/app"
	pkgoptions "github.com/loitder/yuling/pkg/options"
)

// DefaultGRPCAddr is the default TCP bind address for ylet's Node API v1 gRPC server.
const DefaultGRPCAddr = "127.0.0.1:9090"

var (
	_ pkgoptions.IOptions = (*NodeOptions)(nil)
	_ pkgoptions.IOptions = (*ClusterOptions)(nil)
	_ pkgoptions.IOptions = (*RuntimeOptions)(nil)
)

// NodeOptions holds node identity, storage root, and preflight flags for ylet.
type NodeOptions struct {
	ID                string `json:"id" mapstructure:"id"`
	AdvertiseEndpoint string `json:"advertise-endpoint" mapstructure:"advertise-endpoint"`
	DataDir           string `json:"data-dir" mapstructure:"data-dir"`
	SkipPreflight     bool   `json:"skip-preflight" mapstructure:"skip-preflight"`
}

// NewNodeOptions returns NodeOptions populated with host defaults.
func NewNodeOptions() *NodeOptions {
	host, _ := os.Hostname()
	return &NodeOptions{
		ID:      strings.TrimSpace(host),
		DataDir: yletruntime.DefaultDataDir,
	}
}

// AddFlags binds dotted node identity and storage flags onto fs using fullPrefix.
func (o *NodeOptions) AddFlags(fs *pflag.FlagSet, fullPrefix string) {
	fs.StringVar(&o.ID, fullPrefix+".id", o.ID, "Unique compute node identifier registered with yl-master (defaults to hostname).")
	fs.StringVar(&o.AdvertiseEndpoint, fullPrefix+".advertise-endpoint", o.AdvertiseEndpoint, "Node API v1 endpoint advertised to yl-master (defaults to the --grpc.addr listen endpoint).")
	fs.StringVar(&o.DataDir, fullPrefix+".data-dir", o.DataDir, "Root XFS (reflink=1) data directory for templates and sandboxes.")
	fs.BoolVar(&o.SkipPreflight, fullPrefix+".skip-preflight", o.SkipPreflight, "Start Node API v1 even if preflight checks report failures.")
}

// Complete normalizes parsed node options.
func (o *NodeOptions) Complete() error {
	o.ID = strings.TrimSpace(o.ID)
	o.AdvertiseEndpoint = strings.TrimSpace(o.AdvertiseEndpoint)
	o.DataDir = strings.TrimSpace(o.DataDir)
	return nil
}

// Validate checks node options.
func (o *NodeOptions) Validate() []error {
	if o.DataDir == "" {
		return []error{errors.New("data-dir must not be empty")}
	}
	return nil
}

// ClusterOptions holds control-plane registration flags for ylet.
type ClusterOptions struct {
	MasterEndpoint string `json:"master-endpoint" mapstructure:"master-endpoint"`
}

// NewClusterOptions returns ClusterOptions with defaults.
func NewClusterOptions() *ClusterOptions {
	return &ClusterOptions{}
}

// AddFlags binds dotted cluster registration flags onto fs using fullPrefix.
func (o *ClusterOptions) AddFlags(fs *pflag.FlagSet, fullPrefix string) {
	fs.StringVar(&o.MasterEndpoint, fullPrefix+".master-endpoint", o.MasterEndpoint, "Optional yl-master ClusterService gRPC endpoint (host:port) for active node registration & heartbeats.")
}

// Complete normalizes cluster options.
func (o *ClusterOptions) Complete() error {
	o.MasterEndpoint = strings.TrimSpace(o.MasterEndpoint)
	return nil
}

// Validate checks cluster options.
func (o *ClusterOptions) Validate() []error {
	return nil
}

// RuntimeOptions holds containerd and Rust yl-shim runtime integration flags.
type RuntimeOptions struct {
	ContainerdSocket string `json:"containerd-socket" mapstructure:"containerd-socket"`
	ShimBinary       string `json:"shim-binary" mapstructure:"shim-binary"`
	ShimExtSocket    string `json:"shim-ext-socket" mapstructure:"shim-ext-socket"`
}

// NewRuntimeOptions returns RuntimeOptions populated with runtime defaults.
func NewRuntimeOptions() *RuntimeOptions {
	return &RuntimeOptions{
		ContainerdSocket: yletruntime.DefaultContainerdSocket,
		ShimBinary:       yletruntime.DefaultShimBinary,
	}
}

// AddFlags binds dotted containerd and yl-shim flags onto fs using fullPrefix.
func (o *RuntimeOptions) AddFlags(fs *pflag.FlagSet, fullPrefix string) {
	fs.StringVar(&o.ContainerdSocket, fullPrefix+".containerd-socket", o.ContainerdSocket, "containerd Unix domain socket path.")
	fs.StringVar(&o.ShimBinary, fullPrefix+".shim-binary", o.ShimBinary, "Rust containerd-shim-v2 executable name or path.")
	fs.StringVar(&o.ShimExtSocket, fullPrefix+".shim-ext-socket", o.ShimExtSocket, "Optional Rust yl-shim ttrpc Unix socket (unix:///...) for live ShimExtService calls.")
}

// Complete normalizes runtime options.
func (o *RuntimeOptions) Complete() error {
	o.ContainerdSocket = strings.TrimSpace(o.ContainerdSocket)
	o.ShimBinary = strings.TrimSpace(o.ShimBinary)
	o.ShimExtSocket = strings.TrimSpace(o.ShimExtSocket)
	return nil
}

// Validate checks runtime options.
func (o *RuntimeOptions) Validate() []error {
	var errs []error
	if o.ContainerdSocket == "" {
		errs = append(errs, errors.New("containerd-socket must not be empty"))
	}
	if o.ShimBinary == "" && o.ShimExtSocket == "" {
		errs = append(errs, errors.New("at least one of shim-binary or shim-ext-socket must be set"))
	}
	return errs
}

// ServerOptions aggregates subsystem option structs for the Go ylet daemon.
type ServerOptions struct {
	Node    *NodeOptions            `json:"node" mapstructure:"node"`
	GRPC    *pkgoptions.GRPCOptions `json:"grpc" mapstructure:"grpc"`
	Cluster *ClusterOptions         `json:"cluster" mapstructure:"cluster"`
	Runtime *RuntimeOptions         `json:"runtime" mapstructure:"runtime"`
}

var (
	_ app.NamedFlagSetOptions = (*ServerOptions)(nil)
	_ app.OptionsCompleter    = (*ServerOptions)(nil)
)

// NewServerOptions returns a ServerOptions instance populated with subsystem defaults.
func NewServerOptions() *ServerOptions {
	grpcOpts := pkgoptions.NewGRPCOptions()
	grpcOpts.Addr = DefaultGRPCAddr

	return &ServerOptions{
		Node:    NewNodeOptions(),
		GRPC:    grpcOpts,
		Cluster: NewClusterOptions(),
		Runtime: NewRuntimeOptions(),
	}
}

// Flags returns named flag sets grouped by subsystem for ylet.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	nodeFS := fss.FlagSet("Node")
	o.Node.AddFlags(nodeFS, "node")
	o.GRPC.AddFlags(nodeFS, "grpc")

	o.Cluster.AddFlags(fss.FlagSet("Cluster"), "cluster")
	o.Runtime.AddFlags(fss.FlagSet("Runtime"), "runtime")

	return fss
}

// Complete normalizes all subsystem options.
func (o *ServerOptions) Complete() error {
	return errors.Join(
		o.Node.Complete(),
		o.Cluster.Complete(),
		o.Runtime.Complete(),
	)
}

// Validate checks all subsystem options and returns aggregated errors.
func (o *ServerOptions) Validate() error {
	var errs []error
	errs = append(errs, o.Node.Validate()...)
	errs = append(errs, o.GRPC.Validate()...)
	errs = append(errs, o.Cluster.Validate()...)
	errs = append(errs, o.Runtime.Validate()...)
	return errors.Join(errs...)
}

// Config converts validated CLI/YAML options into a runtime ylet.Config.
func (o *ServerOptions) Config() (*ylet.Config, error) {
	return &ylet.Config{
		GRPCOptions:       o.GRPC,
		DataDir:           o.Node.DataDir,
		SkipPreflight:     o.Node.SkipPreflight,
		MasterEndpoint:    o.Cluster.MasterEndpoint,
		NodeID:            o.Node.ID,
		AdvertiseEndpoint: o.Node.AdvertiseEndpoint,
		ContainerdSocket:  o.Runtime.ContainerdSocket,
		ShimBinary:        o.Runtime.ShimBinary,
		ShimExtSocket:     o.Runtime.ShimExtSocket,
	}, nil
}
