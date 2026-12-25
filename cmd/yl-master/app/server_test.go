package app_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	masterapp "github.com/loitder/yuling/cmd/yl-master/app"
	masteropts "github.com/loitder/yuling/cmd/yl-master/app/options"
	"github.com/loitder/yuling/pkg/app"
)

func TestMasterExampleYAMLConfigLoadsAndValidates(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "..", "configs", "yl-master.yaml")
	opts := masteropts.NewServerOptions()

	var out, errOut bytes.Buffer
	application := app.NewApp(
		"yl-master",
		"test",
		app.WithOptions(opts),
		app.WithIOStreams(&out, &errOut),
		app.WithRunFunc(func(context.Context) error { return nil }),
	)
	application.Command().SetArgs([]string{"-c", cfgPath, "--listen", "0.0.0.0:18080"})

	if err := application.RunContext(context.Background()); err != nil {
		t.Fatalf("load configs/yl-master.yaml: %v", err)
	}
	if opts.HTTP.Addr != "0.0.0.0:18080" {
		t.Fatalf("expected CLI --listen override, got %q", opts.HTTP.Addr)
	}
	if opts.ClusterGRPC.Endpoint != "127.0.0.1:9080" || opts.Lease.NodeLeaseTTL != 15*time.Second {
		t.Fatalf("unexpected YAML options: grpc=%+v lease=%+v", opts.ClusterGRPC, opts.Lease)
	}

	// Ensure production NewApp wires --config cleanly.
	prod := masterapp.NewApp(app.WithIOStreams(&out, &errOut))
	if prod.Command().Flags().Lookup("config") == nil {
		t.Fatal("expected yl-master to register --config flag")
	}
}
