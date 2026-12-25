package app_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	yletapp "github.com/loitder/yuling/cmd/ylet/app"
	yletopts "github.com/loitder/yuling/cmd/ylet/app/options"
	"github.com/loitder/yuling/pkg/app"
)

func TestYletExampleYAMLConfigLoadsAndValidates(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "..", "configs", "ylet.yaml")
	opts := yletopts.NewServerOptions()

	var out, errOut bytes.Buffer
	application := app.NewApp(
		"ylet",
		"test",
		app.WithOptions(opts),
		app.WithIOStreams(&out, &errOut),
		app.WithRunFunc(func(context.Context) error { return nil }),
	)
	application.Command().SetArgs([]string{"-c", cfgPath, "--node-id", "custom-node"})

	if err := application.RunContext(context.Background()); err != nil {
		t.Fatalf("load configs/ylet.yaml: %v", err)
	}
	if opts.Node.NodeID != "custom-node" {
		t.Fatalf("expected CLI --node-id override, got %q", opts.Node.NodeID)
	}
	if opts.Cluster.MasterEndpoint != "127.0.0.1:9080" || opts.Runtime.ShimBinary != "containerd-shim-yuling-v2" {
		t.Fatalf("unexpected YAML options: cluster=%+v runtime=%+v", opts.Cluster, opts.Runtime)
	}

	prod := yletapp.NewApp(app.WithIOStreams(&out, &errOut))
	if prod.Command().Flags().Lookup("config") == nil {
		t.Fatal("expected ylet to register --config flag")
	}
}
