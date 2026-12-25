// Package options defines categorized CLI/YAML option groups for ylet and
// translates validated flags into an internal/ylet.DaemonConfig.
package options

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/shimclient"
	"github.com/loitder/yuling/internal/ylet"
	"github.com/loitder/yuling/pkg/app"
	pkgoptions "github.com/loitder/yuling/pkg/options"
)

// NodeOptions holds node identity, storage root, and preflight flags for ylet.
type NodeOptions struct {
	ID                string `mapstructure:"id"`
	AdvertiseEndpoint string `mapstructure:"advertise-endpoint"`
	DataDir           string `mapstructure:"data-dir"`
	SkipPreflight     bool   `mapstructure:"skip-preflight"`
}

// NewNodeOptions returns NodeOptions populated with host defaults.
func NewNodeOptions() *NodeOptions {
	host, _ := os.Hostname()
	return &NodeOptions{
		ID:      strings.TrimSpace(host),
		DataDir: ylet.DefaultDataDir,
	}
}

// AddFlags binds dotted node identity and storage flags onto fs.
func (o *NodeOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.ID, "node.id", o.ID, "Unique compute node identifier registered with yl-master (defaults to hostname)")
	fs.StringVar(&o.AdvertiseEndpoint, "node.advertise-endpoint", o.AdvertiseEndpoint, "Node API v1 endpoint advertised to yl-master (defaults to --grpc.endpoint)")
	fs.StringVar(&o.DataDir, "node.data-dir", o.DataDir, "Root XFS (reflink=1) data directory for templates and sandboxes")
	fs.BoolVar(&o.SkipPreflight, "node.skip-preflight", o.SkipPreflight, "Start Node API v1 even if preflight checks report failures")
}

// Complete normalizes parsed node options.
func (o *NodeOptions) Complete() error {
	o.ID = strings.TrimSpace(o.ID)
	o.AdvertiseEndpoint = strings.TrimSpace(o.AdvertiseEndpoint)
	o.DataDir = strings.TrimSpace(o.DataDir)
	return nil
}

// Validate checks node options.
func (o *NodeOptions) Validate() error {
	if o.DataDir == "" {
		return errors.New("--node.data-dir must not be empty")
	}
	return nil
}

// ClusterOptions holds control-plane registration flags for ylet.
type ClusterOptions struct {
	MasterEndpoint string `mapstructure:"master-endpoint"`
}

// NewClusterOptions returns ClusterOptions with defaults.
func NewClusterOptions() *ClusterOptions {
	return &ClusterOptions{}
}

// AddFlags binds dotted cluster registration flags onto fs.
func (o *ClusterOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.MasterEndpoint, "cluster.master-endpoint", o.MasterEndpoint, "Optional yl-master ClusterService gRPC endpoint (host:port or unix:///...) for active node registration & heartbeats")
}

// Complete normalizes cluster options.
func (o *ClusterOptions) Complete() error {
	o.MasterEndpoint = strings.TrimSpace(o.MasterEndpoint)
	return nil
}

// Validate checks cluster options.
func (o *ClusterOptions) Validate() error {
	return nil
}

// RuntimeOptions holds containerd and Rust yl-shim runtime integration flags.
type RuntimeOptions struct {
	ContainerdSocket string `mapstructure:"containerd-socket"`
	ShimBinary       string `mapstructure:"shim-binary"`
	ShimExtSocket    string `mapstructure:"shim-ext-socket"`
}

// NewRuntimeOptions returns RuntimeOptions populated with runtime defaults.
func NewRuntimeOptions() *RuntimeOptions {
	return &RuntimeOptions{
		ContainerdSocket: ylet.DefaultContainerdSocket,
		ShimBinary:       ylet.DefaultShimBinary,
	}
}

// AddFlags binds dotted containerd and yl-shim flags onto fs.
func (o *RuntimeOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.ContainerdSocket, "runtime.containerd-socket", o.ContainerdSocket, "containerd Unix domain socket path")
	fs.StringVar(&o.ShimBinary, "runtime.shim-binary", o.ShimBinary, "Rust containerd-shim-v2 executable name or path")
	fs.StringVar(&o.ShimExtSocket, "runtime.shim-ext-socket", o.ShimExtSocket, "Optional Rust yl-shim ttrpc Unix socket (unix:///...) for live ShimExtService calls")
}

// Complete normalizes runtime options.
func (o *RuntimeOptions) Complete() error {
	o.ContainerdSocket = strings.TrimSpace(o.ContainerdSocket)
	o.ShimBinary = strings.TrimSpace(o.ShimBinary)
	o.ShimExtSocket = strings.TrimSpace(o.ShimExtSocket)
	return nil
}

// Validate checks runtime options.
func (o *RuntimeOptions) Validate() error {
	var errs []error
	if o.ContainerdSocket == "" {
		errs = append(errs, errors.New("--runtime.containerd-socket must not be empty"))
	}
	if o.ShimBinary == "" && o.ShimExtSocket == "" {
		errs = append(errs, errors.New("at least one of --runtime.shim-binary or --runtime.shim-ext-socket must be set"))
	}
	return errors.Join(errs...)
}

// ServerOptions aggregates subsystem option structs for the Go ylet daemon.
type ServerOptions struct {
	Node    *NodeOptions            `mapstructure:"node"`
	GRPC    *pkgoptions.GRPCOptions `mapstructure:"grpc"`
	Cluster *ClusterOptions         `mapstructure:"cluster"`
	Runtime *RuntimeOptions         `mapstructure:"runtime"`
}

var (
	_ app.NamedFlagSetOptions = (*ServerOptions)(nil)
	_ app.OptionsCompleter    = (*ServerOptions)(nil)
)

// NewServerOptions returns a ServerOptions instance populated with subsystem defaults.
func NewServerOptions() *ServerOptions {
	return &ServerOptions{
		Node: NewNodeOptions(),
		GRPC: pkgoptions.NewGRPCOptions(
			nodeclient.DefaultEndpoint,
			pkgoptions.WithGRPCListenUsage("Node API v1 gRPC listen endpoint (unix:///... or grpc://host:port)"),
		),
		Cluster: NewClusterOptions(),
		Runtime: NewRuntimeOptions(),
	}
}

// Flags returns named flag sets grouped by subsystem for ylet.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	nodeFS := fss.FlagSet("Node")
	o.Node.AddFlags(nodeFS)
	o.GRPC.AddFlags(nodeFS)

	o.Cluster.AddFlags(fss.FlagSet("Cluster"))
	o.Runtime.AddFlags(fss.FlagSet("Runtime"))

	return fss
}

// Complete normalizes all subsystem options and fills derived defaults.
func (o *ServerOptions) Complete() error {
	if err := errors.Join(
		o.Node.Complete(),
		o.GRPC.Complete(),
		o.Cluster.Complete(),
		o.Runtime.Complete(),
	); err != nil {
		return err
	}
	if o.Node.AdvertiseEndpoint == "" {
		o.Node.AdvertiseEndpoint = o.GRPC.Endpoint
	}
	return nil
}

// Validate checks all subsystem options and returns aggregated errors.
func (o *ServerOptions) Validate() error {
	return errors.Join(
		o.Node.Validate(),
		o.GRPC.Validate(),
		o.Cluster.Validate(),
		o.Runtime.Validate(),
	)
}

// Config converts validated CLI/YAML options into a runtime ylet.DaemonConfig.
func (o *ServerOptions) Config() (*ylet.DaemonConfig, error) {
	var hostProber ylet.HostProber
	var shimProber ylet.ShimProber

	if o.Runtime.ShimExtSocket != "" {
		sc, err := shimclient.New(o.Runtime.ShimExtSocket)
		if err != nil {
			return nil, fmt.Errorf("invalid --runtime.shim-ext-socket: %w", err)
		}
		tp, err := ylet.NewTTRPCProber(sc)
		if err != nil {
			return nil, err
		}
		hostProber = tp
		shimProber = tp
	} else {
		ep := ylet.NewExecShimProber(o.Runtime.ShimBinary)
		hostProber = ep
		shimProber = ep
	}

	return &ylet.DaemonConfig{
		Server: ylet.Config{
			ListenEndpoint:   o.GRPC.Endpoint,
			DataDir:          o.Node.DataDir,
			ShutdownTimeout:  o.GRPC.ShutdownTimeout,
			HostProber:       hostProber,
			ContainerdProber: ylet.NewContainerdClientProber(o.Runtime.ContainerdSocket),
			ShimProber:       shimProber,
		},
		SkipPreflight:     o.Node.SkipPreflight,
		MasterEndpoint:    o.Cluster.MasterEndpoint,
		NodeID:            o.Node.ID,
		AdvertiseEndpoint: o.Node.AdvertiseEndpoint,
	}, nil
}
