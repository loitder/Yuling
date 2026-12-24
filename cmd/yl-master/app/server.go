// Package app bootstraps and runs the yl-master control plane daemon.
package app

import (
	"context"
	"fmt"

	"github.com/loitder/yuling/cmd/yl-master/app/options"
	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/pkg/app"
)

var _ apiserver.MasterService = (*master.Service)(nil)

const (
	binaryName  = "yl-master"
	commandDesc = `The yl-master server hosts the Yuling northbound API server (internal/apiserver)
and cluster orchestration core (internal/master) in a single process.
It exposes E2B-compatible HTTP endpoints, native MCP (/mcp) routes, and
orchestrates downstream ylet compute nodes over Node API v1 (gRPC).`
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
		defer func() { _ = cfg.PrimaryNode.Close() }()

		masterSvc, err := master.New(master.Config{
			PrimaryNode: cfg.PrimaryNode,
		})
		if err != nil {
			return fmt.Errorf("create master service: %w", err)
		}

		srv, err := apiserver.New(apiserver.Config{
			Addr:              cfg.ListenAddr,
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			ShutdownTimeout:   cfg.ShutdownTimeout,
			Master:            masterSvc,
		})
		if err != nil {
			return fmt.Errorf("create apiserver: %w", err)
		}

		return srv.Run(ctx)
	}
}
