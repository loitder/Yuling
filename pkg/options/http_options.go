// Package options provides reusable subsystem CLI option structs (HTTP, gRPC, etc.)
// shared across Yuling server daemons, following the onex/Kubernetes genericoptions pattern.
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
	ReadHeaderTimeout time.Duration `mapstructure:"read_header_timeout"`
	ShutdownTimeout   time.Duration `mapstructure:"shutdown_timeout"`

	listenUsage string
}

var (
	_ app.FlagSetOptions   = (*HTTPOptions)(nil)
	_ app.OptionsCompleter = (*HTTPOptions)(nil)
)

// NewHTTPOptions returns an HTTPOptions populated with safe defaults.
func NewHTTPOptions(defaultAddr, listenUsage string) *HTTPOptions {
	if strings.TrimSpace(listenUsage) == "" {
		listenUsage = "HTTP listen address (host:port)"
	}
	return &HTTPOptions{
		Addr:              defaultAddr,
		ReadHeaderTimeout: DefaultHTTPReadHeaderTimeout,
		ShutdownTimeout:   DefaultHTTPShutdownTimeout,
		listenUsage:       listenUsage,
	}
}

// AddFlags binds HTTP server flags onto fs.
func (o *HTTPOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.Addr, "listen", o.Addr, o.listenUsage)
	fs.DurationVar(&o.ReadHeaderTimeout, "http-read-header-timeout", o.ReadHeaderTimeout, "HTTP read header timeout")
	fs.DurationVar(&o.ShutdownTimeout, "http-shutdown-timeout", o.ShutdownTimeout, "Graceful HTTP shutdown timeout")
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
		errs = append(errs, fmt.Errorf("invalid --listen address %q: %w", o.Addr, err))
	}
	if o.ReadHeaderTimeout <= 0 {
		errs = append(errs, errors.New("--http-read-header-timeout must be positive"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--http-shutdown-timeout must be positive"))
	}
	return errors.Join(errs...)
}
