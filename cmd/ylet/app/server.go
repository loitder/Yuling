// Package app bootstraps and runs the Go ylet compute node agent daemon.
package app

import (
	"context"
	"fmt"
	"log"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/cmd/ylet/app/options"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet"
	"github.com/loitder/yuling/pkg/app"
)

const (
	binaryName  = "ylet"
	commandDesc = `The ylet daemon is the Go compute node agent of Yuling (aligned with Cubelet).
It serves Node API v1 (gRPC) to yl-master/ylctl and orchestrates local
containerd plus the Rust yl-shim (containerd-shim-yuling-v2) runtime over ttrpc.`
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

		srv, err := ylet.New(*cfg)
		if err != nil {
			return fmt.Errorf("create ylet server: %w", err)
		}

		report := srv.RunDoctorReport(ctx)
		for _, item := range report.GetChecks() {
			log.Printf("preflight [%s] %-16s %s", badge(item.GetStatus()), item.GetName(), item.GetDetail())
		}
		if !opts.SkipPreflight && !nodeclient.IsDoctorHealthy(report) {
			return fmt.Errorf(
				"host/runtime preflight checks failed against %s; fix readiness issues or pass --skip-preflight",
				opts.DataDir,
			)
		}

		return srv.Run(ctx)
	}
}

func badge(status nodev1.CheckStatus) string {
	switch status {
	case nodev1.CheckStatus_CHECK_STATUS_PASS:
		return "PASS"
	case nodev1.CheckStatus_CHECK_STATUS_WARN:
		return "WARN"
	case nodev1.CheckStatus_CHECK_STATUS_FAIL:
		return "FAIL"
	default:
		return "UNKN"
	}
}
