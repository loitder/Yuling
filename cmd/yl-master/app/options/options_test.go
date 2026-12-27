package options_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/loitder/yuling/cmd/yl-master/app/options"
	"github.com/loitder/yuling/pkg/app"
)

func TestDefaultConfigTemplateMatchesServerOptions(t *testing.T) {
	opts := options.NewServerOptions()
	var out, errOut bytes.Buffer

	application := app.NewApp(
		"yl-master",
		"test",
		app.WithOptions(opts),
		app.WithIOStreams(&out, &errOut),
		app.WithRunFunc(func(context.Context) error {
			_, err := opts.Config()
			return err
		}),
	)
	cfgPath := filepath.Join("..", "..", "..", "..", "configs", "yl-master.yaml")
	application.Command().SetArgs([]string{"-c", cfgPath})

	if err := application.RunContext(t.Context()); err != nil {
		t.Fatalf("configs/yl-master.yaml drifted from ServerOptions: %v", err)
	}
}
