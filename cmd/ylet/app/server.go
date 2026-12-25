// Package app bootstraps and runs the Go ylet compute node agent daemon.
package app

import (
	"context"
	"fmt"

	"github.com/loitder/yuling/cmd/ylet/app/options"
	"github.com/loitder/yuling/pkg/app"
)

const (
	binaryName  = "ylet"
	commandDesc = `The ylet daemon is the Go compute node agent of Yuling (aligned with Cubelet).
It serves Node API v1 (gRPC) to yl-master/ylctl, actively registers and sends
lease heartbeats to yl-master when --cluster.master-endpoint is set, and orchestrates
local containerd plus the Rust yl-shim (containerd-shim-yuling-v2) runtime over ttrpc.`
)

// NewApp creates and returns a configured App for ylet.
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
		"Launch the Yuling compute node agent daemon",
		appOpts...,
	)
}

func run(opts *options.ServerOptions) app.RunFunc {
	return func(ctx context.Context) error {
		cfg, err := opts.Config()
		if err != nil {
			return fmt.Errorf("build ylet config: %w", err)
		}

		daemon, err := cfg.Complete().New()
		if err != nil {
			return fmt.Errorf("create ylet daemon: %w", err)
		}

		return daemon.Run(ctx)
	}
}
