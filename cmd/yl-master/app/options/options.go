// Package options defines CLI flags and configuration builders for yl-master.
package options

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/pkg/app"
)

// ServerOptions holds all command-line flags for the yl-master daemon.
type ServerOptions struct {
	ListenAddr        string
	NodeEndpoint      string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
}

// RuntimeConfig holds validated dependencies required to assemble yl-master.
type RuntimeConfig struct {
	ListenAddr        string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	PrimaryNode       *nodeclient.Client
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
		NodeEndpoint:      nodeclient.DefaultEndpoint,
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

	nodeFS := fss.FlagSet("Node")
	nodeFS.StringVar(&o.NodeEndpoint, "node-endpoint", o.NodeEndpoint, "Downstream ylet gRPC endpoint (unix:///... or grpc://host:port)")

	return fss
}

// Complete normalizes parsed option values before validation.
func (o *ServerOptions) Complete() error {
	o.ListenAddr = strings.TrimSpace(o.ListenAddr)
	o.NodeEndpoint = strings.TrimSpace(o.NodeEndpoint)
	return nil
}

// Validate checks that all configured server options are valid.
func (o *ServerOptions) Validate() error {
	var errs []error

	if _, _, err := net.SplitHostPort(o.ListenAddr); err != nil {
		errs = append(errs, fmt.Errorf("invalid --listen address %q: %w", o.ListenAddr, err))
	}
	if o.NodeEndpoint == "" {
		errs = append(errs, errors.New("--node-endpoint must not be empty"))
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
	node, err := nodeclient.New(o.NodeEndpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid --node-endpoint: %w", err)
	}

	return &RuntimeConfig{
		ListenAddr:        o.ListenAddr,
		ReadHeaderTimeout: o.ReadHeaderTimeout,
		ShutdownTimeout:   o.ShutdownTimeout,
		PrimaryNode:       node,
	}, nil
}
