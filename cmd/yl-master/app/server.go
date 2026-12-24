// Package app bootstraps and runs the yl-master control plane daemon.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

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
It accepts active node registrations and lease heartbeats from ylet nodes over
ClusterService gRPC, manages a dynamic southbound NodeClientPool, and exposes
E2B-compatible HTTP endpoints and native MCP (/mcp) routes.`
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

		masterSvc, err := master.New(master.Config{
			HeartbeatInterval: cfg.HeartbeatInterval,
			NodeLeaseTTL:      cfg.NodeLeaseTTL,
		})
		if err != nil {
			return fmt.Errorf("create master service: %w", err)
		}
		defer func() { _ = masterSvc.Close() }()

		clusterGRPC, err := master.NewClusterGRPCServer(master.ClusterGRPCConfig{
			ListenEndpoint:  cfg.ClusterGRPCListen,
			ShutdownTimeout: cfg.ShutdownTimeout,
			Service:         masterSvc,
		})
		if err != nil {
			return fmt.Errorf("create cluster gRPC server: %w", err)
		}

		apiSrv, err := apiserver.New(apiserver.Config{
			Addr:              cfg.ListenAddr,
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			ShutdownTimeout:   cfg.ShutdownTimeout,
			Master:            masterSvc,
		})
		if err != nil {
			return fmt.Errorf("create apiserver: %w", err)
		}

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		errCh := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			if err := clusterGRPC.Run(runCtx); err != nil {
				errCh <- fmt.Errorf("cluster gRPC server: %w", err)
				cancel()
			}
		}()

		go func() {
			defer wg.Done()
			if err := apiSrv.Run(runCtx); err != nil {
				errCh <- fmt.Errorf("northbound apiserver: %w", err)
				cancel()
			}
		}()

		wg.Wait()
		close(errCh)

		var errs []error
		for runErr := range errCh {
			errs = append(errs, runErr)
		}
		return errors.Join(errs...)
	}
}
