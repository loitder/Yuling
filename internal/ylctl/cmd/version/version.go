// Package version implements the "ylctl version" subcommand.
package version

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
	pkgversion "github.com/loitder/yuling/pkg/version"
)

const versionExample = `  # Print CLI version and target platform
  ylctl version

  # Print machine-readable JSON version metadata
  ylctl version --output json`

// Options holds flags and streams for the version command.
type Options struct {
	Short  bool
	Output string

	cmdutil.IOStreams
}

// NewOptions returns initialized Options.
func NewOptions(ioStreams cmdutil.IOStreams) *Options {
	return &Options{
		IOStreams: ioStreams,
	}
}

// NewCmdVersion creates the "ylctl version" Cobra command.
func NewCmdVersion(ioStreams cmdutil.IOStreams) *cobra.Command {
	o := NewOptions(ioStreams)

	cmd := &cobra.Command{
		Use:     "version",
		Short:   "Print CLI version and target architecture",
		Long:    "Print the ylctl client version, build metadata, and target platform.",
		Example: versionExample,
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := o.Complete(); err != nil {
				return err
			}
			if err := o.Validate(); err != nil {
				return err
			}
			return o.Run()
		},
	}

	cmd.Flags().BoolVar(&o.Short, "short", o.Short, "Print just the semantic version number")
	cmd.Flags().StringVarP(&o.Output, "output", "o", o.Output, "Output format (json)")

	return cmd
}

// Complete normalizes parsed options.
func (o *Options) Complete() error {
	o.Output = strings.ToLower(strings.TrimSpace(o.Output))
	return nil
}

// Validate checks that command flags are valid.
func (o *Options) Validate() error {
	if o.Output != "" && o.Output != "json" {
		return errors.New(`--output must be "json"`)
	}
	return nil
}

// Run writes the formatted version information to IOStreams.Out.
func (o *Options) Run() error {
	info := pkgversion.Get()

	switch o.Output {
	case "json":
		enc := json.NewEncoder(o.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	case "":
		if o.Short {
			fmt.Fprintln(o.Out, info.GitVersion)
			return nil
		}
		fmt.Fprintln(o.Out, info.String("ylctl"))
		return nil
	default:
		return fmt.Errorf("unsupported --output format %q", o.Output)
	}
}
