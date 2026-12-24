// Package app bootstraps and runs the yl-master control plane daemon.
package app

import (
	"context"
	"fmt"
	"io"

	"github.com/loitder/yuling/cmd/yl-master/app/options"
	"github.com/loitder/yuling/internal/controlplane"
	"github.com/loitder/yuling/pkg/app"
)

const (
	binaryName  = "yl-master"
	commandDesc = `The yl-master server is the northbound Go control plane and gateway of Yuling.
It exposes E2B-compatible HTTP endpoints, native MCP (/mcp) routes, and
orchestrates downstream Rust ylet compute nodes over Node API v1 (gRPC).`
)

// NewApp creates and returns a configured App for yl-master.
func NewApp(extraOpts ...app.Option) *app.App {
	opts := options.NewServerOptions()
	appOpts := []app.Option{
		app.WithDescription(commandDesc),
		app.WithOptions(opts),
		app.WithDefaultValidArgs(),
		app.WithRunFunc(run(opts)),
	}
	appOpts = append(appOpts, extraOpts...)

	return app.NewApp(
		binaryName,
		"Launch the Yuling control plane server",
		appOpts...,
	)
}

func run(opts *options.ServerOptions) app.RunFunc {
	return func(ctx context.Context) error {
		cfg, err := opts.Config()
		if err != nil {
			return fmt.Errorf("build server config: %w", err)
		}
		if closer, ok := cfg.PrimaryNode.(io.Closer); ok {
			defer func() { _ = closer.Close() }()
		}

		srv, err := controlplane.New(*cfg)
		if err != nil {
			return fmt.Errorf("create controlplane server: %w", err)
		}

		return srv.Run(ctx)
	}
}
