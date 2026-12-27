package options_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/loitder/yuling/cmd/ylet/app/options"
	"github.com/loitder/yuling/pkg/app"
)

func TestDefaultConfigTemplateMatchesServerOptions(t *testing.T) {
	opts := options.NewServerOptions()
	var out, errOut bytes.Buffer

	application := app.NewApp(
		"ylet",
		"test",
		app.WithOptions(opts),
		app.WithIOStreams(&out, &errOut),
		app.WithRunFunc(func(context.Context) error {
			_, err := opts.Config()
			return err
		}),
	)
	cfgPath := filepath.Join("..", "..", "..", "..", "configs", "ylet.yaml")
	application.Command().SetArgs([]string{"-c", cfgPath})

	if err := application.RunContext(t.Context()); err != nil {
		t.Fatalf("configs/ylet.yaml drifted from ServerOptions: %v", err)
	}
}
