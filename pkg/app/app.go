// Package app provides a reusable Cobra-based application skeleton inspired by
// github.com/onexstack/onex. It standardizes flag grouping, --version handling,
// options Complete/Validate lifecycle hooks, and signal-aware graceful shutdown.
package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/loitder/yuling/pkg/version"
)

// RunFunc is the main entry point executed after CLI flags are parsed,
// completed, and validated. The context is canceled on OS termination signals.
type RunFunc func(ctx context.Context) error

// Option configures an App instance.
type Option func(*App)

// App wraps a root Cobra command and manages its execution lifecycle.
type App struct {
	name        string
	shortDesc   string
	description string
	run         RunFunc
	cmd         *cobra.Command
	args        cobra.PositionalArgs
	options     any

	noVersion bool
	noConfig  bool
	envPrefix string
	silence   bool
	signals   []os.Signal
	out       io.Writer
	errOut    io.Writer

	showVersion bool
	configFile  string
}

// WithDescription sets the long description shown in help output.
func WithDescription(desc string) Option {
	return func(a *App) {
		a.description = desc
	}
}

// WithOptions attaches an options struct implementing FlagSetOptions or
// NamedFlagSetOptions (and optionally OptionsCompleter).
func WithOptions(opts any) Option {
	return func(a *App) {
		a.options = opts
	}
}

// WithRunFunc sets the signal-aware run callback executed by the command.
func WithRunFunc(run RunFunc) Option {
	return func(a *App) {
		a.run = run
	}
}

// WithValidArgs sets a custom Cobra positional argument validator.
func WithValidArgs(args cobra.PositionalArgs) Option {
	return func(a *App) {
		a.args = args
	}
}

// WithDefaultValidArgs rejects unexpected positional arguments with a clear
// error message matching the onex convention.
func WithDefaultValidArgs() Option {
	return func(a *App) {
		a.args = func(cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				if len(arg) > 0 {
					return fmt.Errorf("%q does not take any arguments, got %q", cmd.CommandPath(), args)
				}
			}
			return nil
		}
	}
}

// WithNoVersion disables the built-in --version flag.
func WithNoVersion() Option {
	return func(a *App) {
		a.noVersion = true
	}
}

// WithNoConfig disables the built-in -c/--config YAML loader and env bindings.
func WithNoConfig() Option {
	return func(a *App) {
		a.noConfig = true
	}
}

// WithEnvPrefix overrides the environment variable prefix used by the config
// loader (defaults to the uppercased binary name, e.g. "yl-master" -> "YL_MASTER").
func WithEnvPrefix(prefix string) Option {
	return func(a *App) {
		a.envPrefix = normalizeEnvPrefix(prefix)
	}
}

// WithSilence suppresses auxiliary startup output.
func WithSilence() Option {
	return func(a *App) {
		a.silence = true
	}
}

// WithSignals overrides the OS signals that cancel the run context.
func WithSignals(sigs ...os.Signal) Option {
	return func(a *App) {
		a.signals = sigs
	}
}

// WithIOStreams sets output writers for stdout and stderr (primarily for tests).
func WithIOStreams(out, errOut io.Writer) Option {
	return func(a *App) {
		if out != nil {
			a.out = out
		}
		if errOut != nil {
			a.errOut = errOut
		}
	}
}

// NewApp constructs a Cobra-backed App with the given binary name, short
// summary, and functional options.
func NewApp(name, shortDesc string, opts ...Option) *App {
	a := &App{
		name:        name,
		shortDesc:   shortDesc,
		description: shortDesc,
		args:        cobra.NoArgs,
		envPrefix:   normalizeEnvPrefix(name),
		signals:     []os.Signal{os.Interrupt, syscall.SIGTERM},
		out:         os.Stdout,
		errOut:      os.Stderr,
		run:         func(context.Context) error { return nil },
	}

	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}

	a.buildCommand()
	return a
}

// Command returns the underlying root *cobra.Command.
func (a *App) Command() *cobra.Command {
	return a.cmd
}

// Run executes the application with a signal-aware context and exits the
// process with a non-zero code on error.
func (a *App) Run() {
	ctx, stop := signal.NotifyContext(context.Background(), a.signals...)
	defer stop()

	if err := a.RunContext(ctx); err != nil {
		fmt.Fprintf(a.errOut, "%s: %v\n", a.name, err)
		os.Exit(1)
	}
}

// RunContext executes the Cobra command with the provided context.
func (a *App) RunContext(ctx context.Context) error {
	return a.cmd.ExecuteContext(ctx)
}

func (a *App) buildCommand() {
	cmd := &cobra.Command{
		Use:           a.name,
		Short:         a.shortDesc,
		Long:          a.description,
		Args:          a.args,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          a.runCommand,
	}
	cmd.SetOut(a.out)
	cmd.SetErr(a.errOut)
	cmd.Flags().SortFlags = true

	var namedFlagSets NamedFlagSets
	hasNamedSections := false

	switch o := a.options.(type) {
	case NamedFlagSetOptions:
		namedFlagSets = o.Flags()
		hasNamedSections = true
		for _, fs := range namedFlagSets.FlagSets {
			cmd.Flags().AddFlagSet(fs.FlagSet)
		}
	case FlagSetOptions:
		o.AddFlags(cmd.Flags())
	}

	if hasNamedSections {
		globalFS := namedFlagSets.FlagSet("global")
		if !a.noConfig {
			globalFS.StringVarP(&a.configFile, "config", "c", "", "Path to YAML/JSON/TOML configuration file")
		}
		if !a.noVersion {
			globalFS.BoolVar(&a.showVersion, "version", false, "Print version information and quit")
		}
		globalFS.BoolP("help", "h", false, fmt.Sprintf("Help for %s", a.name))
		cmd.Flags().AddFlagSet(globalFS)

		setSectionedUsageAndHelp(cmd, namedFlagSets)
	} else {
		if !a.noConfig {
			cmd.Flags().StringVarP(&a.configFile, "config", "c", "", "Path to YAML/JSON/TOML configuration file")
		}
		if !a.noVersion {
			cmd.Flags().BoolVar(&a.showVersion, "version", false, "Print version information and quit")
		}
	}

	a.cmd = cmd
}

func (a *App) runCommand(cmd *cobra.Command, _ []string) error {
	if a.showVersion {
		fmt.Fprintln(cmd.OutOrStdout(), version.Get().String(a.name))
		return nil
	}

	if a.options != nil {
		if err := a.loadConfig(cmd); err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		if completer, ok := a.options.(OptionsCompleter); ok {
			if err := completer.Complete(); err != nil {
				return fmt.Errorf("complete options: %w", err)
			}
		}
		if validator, ok := a.options.(OptionsValidator); ok {
			if err := validator.Validate(); err != nil {
				return fmt.Errorf("invalid options: %w", err)
			}
		}
	}

	if a.run != nil {
		return a.run(cmd.Context())
	}
	return nil
}

func setSectionedUsageAndHelp(cmd *cobra.Command, fss NamedFlagSets) {
	cmd.SetUsageFunc(func(c *cobra.Command) error {
		writeSectionedUsage(c.OutOrStderr(), c, fss)
		return nil
	})
	cmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
		out := c.OutOrStdout()
		if desc := strings.TrimSpace(c.Long); desc != "" {
			fmt.Fprintf(out, "%s\n\n", desc)
		} else if c.Short != "" {
			fmt.Fprintf(out, "%s\n\n", c.Short)
		}
		writeSectionedUsage(out, c, fss)
	})
}

func writeSectionedUsage(w io.Writer, cmd *cobra.Command, fss NamedFlagSets) {
	fmt.Fprintf(w, "Usage:\n  %s [flags]\n", cmd.CommandPath())
	for _, fs := range fss.FlagSets {
		if !fs.HasAvailableFlags() {
			continue
		}
		fmt.Fprintf(w, "\n%s flags:\n\n%s", formatSectionTitle(fs.Name), fs.FlagUsagesWrapped(100))
	}
}

func formatSectionTitle(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "General"
	}
	runes := []rune(trimmed)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}
