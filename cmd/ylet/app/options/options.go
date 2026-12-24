// Package options defines CLI flags and configuration builders for ylet.
package options

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/shimclient"
	"github.com/loitder/yuling/internal/ylet"
	"github.com/loitder/yuling/pkg/app"
)

// ServerOptions holds all command-line flags for the Go ylet daemon.
type ServerOptions struct {
	ListenEndpoint    string
	AdvertiseEndpoint string
	NodeID            string
	MasterEndpoint    string
	DataDir           string
	ContainerdSocket  string
	ShimBinary        string
	ShimExtSocket     string
	SkipPreflight     bool
	ShutdownTimeout   time.Duration
}

// RuntimeConfig holds validated settings to run ylet and optional master registration.
type RuntimeConfig struct {
	Server            ylet.Config
	MasterEndpoint    string
	NodeID            string
	AdvertiseEndpoint string
}

// Ensure ServerOptions implements app.NamedFlagSetOptions and app.OptionsCompleter.
var (
	_ app.NamedFlagSetOptions = (*ServerOptions)(nil)
	_ app.OptionsCompleter    = (*ServerOptions)(nil)
)

// NewServerOptions returns a ServerOptions instance populated with defaults.
func NewServerOptions() *ServerOptions {
	host, _ := os.Hostname()
	return &ServerOptions{
		ListenEndpoint:   nodeclient.DefaultEndpoint,
		NodeID:           strings.TrimSpace(host),
		DataDir:          ylet.DefaultDataDir,
		ContainerdSocket: ylet.DefaultContainerdSocket,
		ShimBinary:       ylet.DefaultShimBinary,
		ShutdownTimeout:  ylet.DefaultShutdownTimeout,
	}
}

// Flags returns named flag sets grouped by subsystem for ylet.
func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()

	nodeFS := fss.FlagSet("Node")
	nodeFS.StringVar(&o.NodeID, "node-id", o.NodeID, "Unique compute node identifier registered with yl-master (defaults to hostname)")
	nodeFS.StringVar(&o.ListenEndpoint, "listen", o.ListenEndpoint, "Node API v1 gRPC listen endpoint (unix:///... or grpc://host:port)")
	nodeFS.StringVar(&o.AdvertiseEndpoint, "advertise-endpoint", o.AdvertiseEndpoint, "Node API v1 endpoint advertised to yl-master (defaults to --listen)")
	nodeFS.StringVar(&o.DataDir, "data-dir", o.DataDir, "Root XFS (reflink=1) data directory for templates and sandboxes")
	nodeFS.BoolVar(&o.SkipPreflight, "skip-preflight", o.SkipPreflight, "Start Node API v1 even if preflight checks report failures")
	nodeFS.DurationVar(&o.ShutdownTimeout, "shutdown-timeout", o.ShutdownTimeout, "Graceful gRPC shutdown timeout")

	clusterFS := fss.FlagSet("Cluster")
	clusterFS.StringVar(&o.MasterEndpoint, "master-endpoint", o.MasterEndpoint, "Optional yl-master ClusterService gRPC endpoint (host:port or unix:///...) for active node registration & heartbeats")

	runtimeFS := fss.FlagSet("Runtime")
	runtimeFS.StringVar(&o.ContainerdSocket, "containerd-socket", o.ContainerdSocket, "containerd Unix domain socket path")
	runtimeFS.StringVar(&o.ShimBinary, "shim-binary", o.ShimBinary, "Rust containerd-shim-v2 executable name or path")
	runtimeFS.StringVar(&o.ShimExtSocket, "shim-ext-socket", o.ShimExtSocket, "Optional Rust yl-shim ttrpc Unix socket (unix:///...) for live ShimExtService calls")

	return fss
}

// Complete normalizes parsed option values before validation.
func (o *ServerOptions) Complete() error {
	o.NodeID = strings.TrimSpace(o.NodeID)
	o.ListenEndpoint = strings.TrimSpace(o.ListenEndpoint)
	o.AdvertiseEndpoint = strings.TrimSpace(o.AdvertiseEndpoint)
	if o.AdvertiseEndpoint == "" {
		o.AdvertiseEndpoint = o.ListenEndpoint
	}
	o.MasterEndpoint = strings.TrimSpace(o.MasterEndpoint)
	o.DataDir = strings.TrimSpace(o.DataDir)
	o.ContainerdSocket = strings.TrimSpace(o.ContainerdSocket)
	o.ShimBinary = strings.TrimSpace(o.ShimBinary)
	o.ShimExtSocket = strings.TrimSpace(o.ShimExtSocket)
	return nil
}

// Validate checks that all configured ylet options are valid.
func (o *ServerOptions) Validate() error {
	var errs []error

	if o.ListenEndpoint == "" {
		errs = append(errs, errors.New("--listen must not be empty"))
	}
	if o.DataDir == "" {
		errs = append(errs, errors.New("--data-dir must not be empty"))
	}
	if o.ContainerdSocket == "" {
		errs = append(errs, errors.New("--containerd-socket must not be empty"))
	}
	if o.ShimBinary == "" && o.ShimExtSocket == "" {
		errs = append(errs, errors.New("at least one of --shim-binary or --shim-ext-socket must be set"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--shutdown-timeout must be positive"))
	}

	return errors.Join(errs...)
}

// Config builds a RuntimeConfig from the validated ServerOptions.
func (o *ServerOptions) Config() (*RuntimeConfig, error) {
	var hostProber ylet.HostProber
	var shimProber ylet.ShimProber

	if o.ShimExtSocket != "" {
		sc, err := shimclient.New(o.ShimExtSocket)
		if err != nil {
			return nil, fmt.Errorf("invalid --shim-ext-socket: %w", err)
		}
		tp, err := ylet.NewTTRPCProber(sc)
		if err != nil {
			return nil, err
		}
		hostProber = tp
		shimProber = tp
	} else {
		ep := ylet.NewExecShimProber(o.ShimBinary)
		hostProber = ep
		shimProber = ep
	}

	return &RuntimeConfig{
		Server: ylet.Config{
			ListenEndpoint:   o.ListenEndpoint,
			DataDir:          o.DataDir,
			ShutdownTimeout:  o.ShutdownTimeout,
			HostProber:       hostProber,
			ContainerdProber: ylet.NewContainerdClientProber(o.ContainerdSocket),
			ShimProber:       shimProber,
		},
		MasterEndpoint:    o.MasterEndpoint,
		NodeID:            o.NodeID,
		AdvertiseEndpoint: o.AdvertiseEndpoint,
	}, nil
}
