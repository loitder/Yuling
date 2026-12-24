// Package cmd builds the root Cobra command and subcommand tree for ylctl,
// following the modular layout of github.com/onexstack/onex/internal/onexctl/cmd.
package cmd

import (
	"github.com/spf13/cobra"

	"github.com/loitder/yuling/internal/ylctl/cmd/doctor"
	"github.com/loitder/yuling/internal/ylctl/cmd/status"
	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
	cmdversion "github.com/loitder/yuling/internal/ylctl/cmd/version"
	"github.com/loitder/yuling/pkg/version"
)

const (
	// GroupBasic groups everyday control plane commands.
	GroupBasic = "basic"
	// GroupTroubleshooting groups node diagnostics and debugging commands.
	GroupTroubleshooting = "troubleshooting"
)

const rootLongDesc = `ylctl is the northbound developer and operator CLI for Yuling.
It manages sandboxes, inspects yl-master control plane health, and diagnoses
downstream Rust ylet compute nodes.`

// NewDefaultYlctlCommand creates the root "ylctl" command bound to process stdio.
func NewDefaultYlctlCommand() *cobra.Command {
	return NewYlctlCommand(cmdutil.DefaultIOStreams())
}

// NewYlctlCommand creates the root "ylctl" command using the provided IOStreams.
func NewYlctlCommand(ioStreams cmdutil.IOStreams) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "ylctl",
		Short:         "ylctl controls the Yuling MicroVM sandbox platform",
		Long:          rootLongDesc,
		Version:       version.Get().String("ylctl"),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	rootCmd.SetIn(ioStreams.In)
	rootCmd.SetOut(ioStreams.Out)
	rootCmd.SetErr(ioStreams.ErrOut)
	rootCmd.SetVersionTemplate("{{.Version}}\n")

	rootCmd.AddGroup(
		&cobra.Group{
			ID:    GroupBasic,
			Title: "Basic Commands:",
		},
		&cobra.Group{
			ID:    GroupTroubleshooting,
			Title: "Troubleshooting and Debugging Commands:",
		},
	)

	statusCmd := status.NewCmdStatus(ioStreams)
	statusCmd.GroupID = GroupBasic

	doctorCmd := doctor.NewCmdDoctor(ioStreams)
	doctorCmd.GroupID = GroupTroubleshooting

	rootCmd.AddCommand(
		statusCmd,
		doctorCmd,
		cmdversion.NewCmdVersion(ioStreams),
	)

	return rootCmd
}
