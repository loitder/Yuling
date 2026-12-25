// Package options provides reusable subsystem CLI/YAML option structs (HTTP,
// gRPC, etc.) shared across Yuling server daemons, following the onex/Kubernetes
// dotted-flag convention so CLI flags, YAML paths, and env vars stay 1:1 aligned.
package options

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/loitder/yuling/pkg/app"
)

// Default HTTP server timeouts applied when constructing HTTPOptions.
const (
	DefaultHTTPReadHeaderTimeout = 10 * time.Second
	DefaultHTTPShutdownTimeout   = 5 * time.Second
)

// HTTPOptions holds CLI flags and YAML/env bindings for an HTTP server subsystem.
type HTTPOptions struct {
	Addr              string        `mapstructure:"addr"`
	ReadHeaderTimeout time.Duration `mapstructure:"read-header-timeout"`
	ShutdownTimeout   time.Duration `mapstructure:"shutdown-timeout"`

	prefix      string
	listenUsage string
}

// HTTPOption customizes dotted prefix or help text for HTTPOptions.
type HTTPOption func(*HTTPOptions)

// WithHTTPPrefix sets the dotted section prefix (defaults to "http").
func WithHTTPPrefix(prefix string) HTTPOption {
	return func(o *HTTPOptions) {
		o.prefix = strings.Trim(strings.TrimSpace(prefix), ".")
	}
}

// WithHTTPListenUsage overrides the help text for the address flag.
func WithHTTPListenUsage(usage string) HTTPOption {
	return func(o *HTTPOptions) {
		o.listenUsage = usage
	}
}

var (
	_ app.FlagSetOptions   = (*HTTPOptions)(nil)
	_ app.OptionsCompleter = (*HTTPOptions)(nil)
)

// NewHTTPOptions returns an HTTPOptions populated with safe defaults.
func NewHTTPOptions(defaultAddr string, opts ...HTTPOption) *HTTPOptions {
	o := &HTTPOptions{
		Addr:              defaultAddr,
		ReadHeaderTimeout: DefaultHTTPReadHeaderTimeout,
		ShutdownTimeout:   DefaultHTTPShutdownTimeout,
		prefix:            "http",
		listenUsage:       "HTTP listen address (host:port)",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

func (o *HTTPOptions) flagName(field string) string {
	if o.prefix == "" {
		return field
	}
	return o.prefix + "." + field
}

// AddFlags binds dotted HTTP server flags onto fs.
func (o *HTTPOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.Addr, o.flagName("addr"), o.Addr, o.listenUsage)
	fs.DurationVar(&o.ReadHeaderTimeout, o.flagName("read-header-timeout"), o.ReadHeaderTimeout, "HTTP read header timeout")
	fs.DurationVar(&o.ShutdownTimeout, o.flagName("shutdown-timeout"), o.ShutdownTimeout, "Graceful HTTP shutdown timeout")
}

// Complete normalizes parsed HTTP options.
func (o *HTTPOptions) Complete() error {
	o.Addr = strings.TrimSpace(o.Addr)
	return nil
}

// Validate checks that all HTTP options are well-formed.
func (o *HTTPOptions) Validate() error {
	var errs []error
	if _, _, err := net.SplitHostPort(o.Addr); err != nil {
		errs = append(errs, fmt.Errorf("invalid --%s %q: %w", o.flagName("addr"), o.Addr, err))
	}
	if o.ReadHeaderTimeout <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive", o.flagName("read-header-timeout")))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive", o.flagName("shutdown-timeout")))
	}
	return errors.Join(errs...)
}
