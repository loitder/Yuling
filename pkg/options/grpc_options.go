package options

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/pkg/app"
)

// DefaultGRPCShutdownTimeout bounds graceful gRPC server draining.
const DefaultGRPCShutdownTimeout = 5 * time.Second

// GRPCOptions holds CLI flags and YAML/env bindings for a gRPC server subsystem (TCP or Unix socket).
type GRPCOptions struct {
	Endpoint        string        `mapstructure:"endpoint"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`

	flagPrefix  string
	listenUsage string
}

// GRPCOption customizes flag naming or help text for GRPCOptions.
type GRPCOption func(*GRPCOptions)

// WithFlagPrefix sets a prefix (for example "grpc-") for the bound flag names.
func WithFlagPrefix(prefix string) GRPCOption {
	return func(o *GRPCOptions) {
		o.flagPrefix = prefix
	}
}

// WithListenUsage overrides the help text for the listen endpoint flag.
func WithListenUsage(usage string) GRPCOption {
	return func(o *GRPCOptions) {
		o.listenUsage = usage
	}
}

var (
	_ app.FlagSetOptions   = (*GRPCOptions)(nil)
	_ app.OptionsCompleter = (*GRPCOptions)(nil)
)

// NewGRPCOptions returns a GRPCOptions populated with safe defaults.
func NewGRPCOptions(defaultEndpoint string, opts ...GRPCOption) *GRPCOptions {
	o := &GRPCOptions{
		Endpoint:        defaultEndpoint,
		ShutdownTimeout: DefaultGRPCShutdownTimeout,
		listenUsage:     "gRPC listen endpoint (unix:///... or host:port)",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

func (o *GRPCOptions) listenFlagName() string {
	return o.flagPrefix + "listen"
}

func (o *GRPCOptions) shutdownFlagName() string {
	return o.flagPrefix + "shutdown-timeout"
}

// AddFlags binds gRPC server flags onto fs.
func (o *GRPCOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.Endpoint, o.listenFlagName(), o.Endpoint, o.listenUsage)
	fs.DurationVar(&o.ShutdownTimeout, o.shutdownFlagName(), o.ShutdownTimeout, "Graceful gRPC shutdown timeout")
}

// Complete normalizes parsed gRPC options.
func (o *GRPCOptions) Complete() error {
	o.Endpoint = strings.TrimSpace(o.Endpoint)
	return nil
}

// Validate checks that all gRPC options are well-formed.
func (o *GRPCOptions) Validate() error {
	var errs []error
	if o.Endpoint == "" {
		errs = append(errs, fmt.Errorf("--%s must not be empty", o.listenFlagName()))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive", o.shutdownFlagName()))
	}
	return errors.Join(errs...)
}
