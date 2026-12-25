package app_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/loitder/yuling/pkg/app"
)

type sampleHTTP struct {
	Addr    string        `mapstructure:"addr"`
	Timeout time.Duration `mapstructure:"timeout"`
}

type sampleOptions struct {
	HTTP    *sampleHTTP `mapstructure:"http"`
	Enabled bool        `mapstructure:"enabled"`
}

func newSampleOptions() *sampleOptions {
	return &sampleOptions{
		HTTP: &sampleHTTP{
			Addr:    "127.0.0.1:8080",
			Timeout: 5 * time.Second,
		},
		Enabled: false,
	}
}

func (o *sampleOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()
	fs := fss.FlagSet("HTTP")
	fs.StringVar(&o.HTTP.Addr, "http.addr", o.HTTP.Addr, "HTTP listen address")
	fs.DurationVar(&o.HTTP.Timeout, "http.timeout", o.HTTP.Timeout, "HTTP timeout")
	fs.BoolVar(&o.Enabled, "enabled", o.Enabled, "Enable feature")
	return fss
}

func (o *sampleOptions) Validate() error { return nil }

func runSampleApp(t *testing.T, opts *sampleOptions, args []string) error {
	t.Helper()
	var out, errOut bytes.Buffer
	application := app.NewApp(
		"yl-sample",
		"sample",
		app.WithOptions(opts),
		app.WithIOStreams(&out, &errOut),
		app.WithRunFunc(func(context.Context) error { return nil }),
	)
	application.Command().SetArgs(args)
	return application.RunContext(context.Background())
}

func TestConfigPrecedenceDefaultsYAMLEnvCLI(t *testing.T) {
	t.Run("defaults preserved with no config or env", func(t *testing.T) {
		opts := newSampleOptions()
		if err := runSampleApp(t, opts, nil); err != nil {
			t.Fatalf("runSampleApp: %v", err)
		}
		if opts.HTTP.Addr != "127.0.0.1:8080" || opts.HTTP.Timeout != 5*time.Second || opts.Enabled {
			t.Fatalf("unexpected defaults: %+v (%+v)", opts, opts.HTTP)
		}
	})

	t.Run("yaml overrides defaults", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "sample.yaml")
		content := "http:\n  addr: 0.0.0.0:9000\n  timeout: 12s\nenabled: true\n"
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}

		opts := newSampleOptions()
		if err := runSampleApp(t, opts, []string{"-c", cfgPath}); err != nil {
			t.Fatalf("runSampleApp: %v", err)
		}
		if opts.HTTP.Addr != "0.0.0.0:9000" || opts.HTTP.Timeout != 12*time.Second || !opts.Enabled {
			t.Fatalf("unexpected yaml values: %+v (%+v)", opts, opts.HTTP)
		}
	})

	t.Run("env works without yaml and overrides yaml", func(t *testing.T) {
		t.Setenv("YL_SAMPLE_HTTP_ADDR", "10.0.0.5:7070")
		t.Setenv("YL_SAMPLE_HTTP_TIMEOUT", "3s")

		opts := newSampleOptions()
		if err := runSampleApp(t, opts, nil); err != nil {
			t.Fatalf("runSampleApp (env only): %v", err)
		}
		if opts.HTTP.Addr != "10.0.0.5:7070" || opts.HTTP.Timeout != 3*time.Second {
			t.Fatalf("unexpected env-only values: %+v", opts.HTTP)
		}

		cfgPath := filepath.Join(t.TempDir(), "sample.yaml")
		content := "http:\n  addr: 0.0.0.0:9000\n  timeout: 12s\n"
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}

		opts2 := newSampleOptions()
		if err := runSampleApp(t, opts2, []string{"--config", cfgPath}); err != nil {
			t.Fatalf("runSampleApp (yaml + env): %v", err)
		}
		if opts2.HTTP.Addr != "10.0.0.5:7070" || opts2.HTTP.Timeout != 3*time.Second {
			t.Fatalf("expected env to override yaml, got %+v", opts2.HTTP)
		}
	})

	t.Run("explicit CLI flag overrides both yaml and env", func(t *testing.T) {
		t.Setenv("YL_SAMPLE_HTTP_ADDR", "10.0.0.5:7070")
		cfgPath := filepath.Join(t.TempDir(), "sample.yaml")
		content := "http:\n  addr: 0.0.0.0:9000\n  timeout: 12s\n"
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}

		opts := newSampleOptions()
		if err := runSampleApp(t, opts, []string{"-c", cfgPath, "--http.addr", "127.0.0.1:19999"}); err != nil {
			t.Fatalf("runSampleApp: %v", err)
		}
		if opts.HTTP.Addr != "127.0.0.1:19999" {
			t.Fatalf("expected CLI flag to win, got %q", opts.HTTP.Addr)
		}
		if opts.HTTP.Timeout != 12*time.Second {
			t.Fatalf("expected non-overridden yaml timeout 12s to remain intact, got %s", opts.HTTP.Timeout)
		}
	})

	t.Run("unknown yaml key fails fast via UnmarshalExact", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "bad.yaml")
		content := "http:\n  adrr: 0.0.0.0:9000\n"
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write yaml: %v", err)
		}

		opts := newSampleOptions()
		err := runSampleApp(t, opts, []string{"-c", cfgPath})
		if err == nil || !strings.Contains(err.Error(), "adrr") {
			t.Fatalf("expected UnmarshalExact error mentioning misspelled key, got %v", err)
		}
	})

	t.Run("missing config file fails clearly", func(t *testing.T) {
		opts := newSampleOptions()
		if err := runSampleApp(t, opts, []string{"-c", "/nonexistent/path/config.yaml"}); err == nil {
			t.Fatal("expected error when explicit config file is missing")
		}
	})
}
