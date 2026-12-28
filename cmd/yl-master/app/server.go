// Package app bootstraps and runs the yl-master control plane daemon.
package app

import (
	"context"
	"fmt"

	"github.com/loitder/yuling/cmd/yl-master/app/options"
	"github.com/loitder/yuling/pkg/app"
)

const (
	binaryName  = "yl-master"
	commandDesc = `The yl-master server hosts the Yuling control plane (internal/ylmaster),
combining the northbound HTTP/E2B/MCP gateway (handler/http) and southbound
ClusterService gRPC server (handler/grpc) over a shared biz and store layer.
It accepts active node registrations and lease heartbeats from ylet nodes and
manages a dynamic southbound NodeClientPool.`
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
			return fmt.Errorf("build yl-master config: %w", err)
		}

		srv, err := cfg.NewServer()
		if err != nil {
			return fmt.Errorf("create yl-master server: %w", err)
		}

		return srv.Run(ctx)
	}
}
