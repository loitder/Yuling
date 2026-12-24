// Package doctor implements the "ylctl doctor" subcommand.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
)

const doctorExample = `  # Probe the local Rust ylet daemon over its default Unix socket
  ylctl doctor

  # Probe a specific ylet gRPC socket or TCP endpoint as JSON
  ylctl doctor --node unix:///var/lib/yuling/run/ylet.sock --json`

// Options holds flags and runtime dependencies for the doctor command.
type Options struct {
	NodeEndpoint string
	AsJSON       bool
	Timeout      time.Duration

	cmdutil.IOStreams
}

// NewOptions returns initialized Options with defaults.
func NewOptions(ioStreams cmdutil.IOStreams) *Options {
	return &Options{
		NodeEndpoint: nodeclient.DefaultEndpoint,
		Timeout:      5 * time.Second,
		IOStreams:    ioStreams,
	}
}

// NewCmdDoctor creates the "ylctl doctor" Cobra command.
func NewCmdDoctor(ioStreams cmdutil.IOStreams) *cobra.Command {
	o := NewOptions(ioStreams)

	cmd := &cobra.Command{
		Use:     "doctor",
		Short:   "Query a Rust ylet node daemon directly over Node API v1 (gRPC)",
		Long:    "Run a direct Node API v1 gRPC doctor check against a Rust ylet node over Unix domain socket or TCP.",
		Example: doctorExample,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Complete(); err != nil {
				return err
			}
			if err := o.Validate(); err != nil {
				return err
			}
			return o.Run(cmd.Context())
		},
	}

	cmd.Flags().StringVar(&o.NodeEndpoint, "node", o.NodeEndpoint, "Rust ylet gRPC endpoint (unix:///... or grpc://host:port)")
	cmd.Flags().BoolVar(&o.AsJSON, "json", o.AsJSON, "Emit machine-readable ProtoJSON")
	cmd.Flags().DurationVar(&o.Timeout, "timeout", o.Timeout, "Request timeout")

	return cmd
}

// Complete normalizes parsed options.
func (o *Options) Complete() error {
	o.NodeEndpoint = strings.TrimSpace(o.NodeEndpoint)
	return nil
}

// Validate checks that command flags are valid.
func (o *Options) Validate() error {
	if o.NodeEndpoint == "" {
		return errors.New("--node must not be empty")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

// Run executes the direct node doctor probe.
func (o *Options) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	client, err := nodeclient.New(o.NodeEndpoint)
	if err != nil {
		return fmt.Errorf("ylctl doctor: %w", err)
	}
	defer func() { _ = client.Close() }()

	reqCtx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()

	report, err := client.Doctor(reqCtx)
	if err != nil {
		return fmt.Errorf("ylctl doctor: %w", err)
	}

	if o.AsJSON {
		raw, err := (protojson.MarshalOptions{
			Multiline:       true,
			Indent:          "  ",
			UseProtoNames:   true,
			EmitUnpopulated: true,
		}).Marshal(report)
		if err != nil {
			return fmt.Errorf("ylctl doctor: encode JSON: %w", err)
		}
		if _, err := fmt.Fprintln(o.Out, string(raw)); err != nil {
			return fmt.Errorf("ylctl doctor: write JSON: %w", err)
		}
	} else {
		fmt.Fprintf(
			o.Out,
			"Yuling Node Doctor via Go gRPC Client (endpoint=%s, os=%s, arch=%s, data_dir=%s)\n",
			client.Endpoint(),
			report.GetOs(),
			report.GetArch(),
			report.GetDataDir(),
		)
		for _, c := range report.GetChecks() {
			fmt.Fprintf(o.Out, "  [%-4s] %-16s %s\n", checkStatusBadge(c.GetStatus()), c.GetName(), c.GetDetail())
		}
	}

	if !nodeclient.IsDoctorHealthy(report) {
		return cmdutil.NewSilentExitError(2)
	}
	return nil
}

func checkStatusBadge(status nodev1.CheckStatus) string {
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
