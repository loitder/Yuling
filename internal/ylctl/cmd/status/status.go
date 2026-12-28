// Package status implements the "ylctl status" subcommand.
package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
)

type nodeStatus struct {
	NodeID            string `json:"node_id"`
	AdvertiseEndpoint string `json:"advertise_endpoint"`
	NodeVersion       string `json:"node_version"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	DataDir           string `json:"data_dir"`
	State             string `json:"state"`
	Healthy           bool   `json:"healthy"`
	ActiveSandboxes   uint32 `json:"active_sandboxes"`
	LastHeartbeatAt   string `json:"last_heartbeat_at,omitempty"`
}

type healthStatus struct {
	ControlPlaneVersion string       `json:"control_plane_version"`
	Status              string       `json:"status"`
	NodesTotal          int          `json:"nodes_total"`
	NodesReady          int          `json:"nodes_ready"`
	Nodes               []nodeStatus `json:"nodes"`
	Error               string       `json:"error,omitempty"`
}

const statusExample = `  # Query local yl-master control plane health
  ylctl status

  # Query a remote yl-master instance and emit JSON
  ylctl status --server http://127.0.0.1:8080 --json`

// Options holds flags and runtime dependencies for the status command.
type Options struct {
	ServerURL string
	AsJSON    bool
	Timeout   time.Duration

	cmdutil.IOStreams
}

// NewOptions returns initialized Options with defaults.
func NewOptions(ioStreams cmdutil.IOStreams) *Options {
	return &Options{
		ServerURL: "http://127.0.0.1:8080",
		Timeout:   5 * time.Second,
		IOStreams: ioStreams,
	}
}

// NewCmdStatus creates the "ylctl status" Cobra command.
func NewCmdStatus(ioStreams cmdutil.IOStreams) *cobra.Command {
	o := NewOptions(ioStreams)

	cmd := &cobra.Command{
		Use:     "status",
		Short:   "Query yl-master control plane and downstream ylet node health",
		Long:    "Query the northbound yl-master /healthz endpoint and inspect control plane and downstream ylet node status.",
		Example: statusExample,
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

	cmd.Flags().StringVar(&o.ServerURL, "server", o.ServerURL, "Northbound yl-master base URL")
	cmd.Flags().BoolVar(&o.AsJSON, "json", o.AsJSON, "Emit machine-readable JSON")
	cmd.Flags().DurationVar(&o.Timeout, "timeout", o.Timeout, "Request timeout")

	return cmd
}

// Complete normalizes parsed options.
func (o *Options) Complete() error {
	o.ServerURL = strings.TrimRight(strings.TrimSpace(o.ServerURL), "/")
	return nil
}

// Validate checks that command flags are valid.
func (o *Options) Validate() error {
	if o.ServerURL == "" {
		return errors.New("--server must not be empty")
	}
	if o.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

// Run executes the status query against yl-master.
func (o *Options) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	target := o.ServerURL + "/healthz"
	reqCtx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("ylctl status: %w", err)
	}

	resp, err := (&http.Client{Timeout: o.Timeout}).Do(req)
	if err != nil {
		return fmt.Errorf("ylctl status: dial %s: %w", target, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return fmt.Errorf("ylctl status: read response: %w", err)
	}

	var health healthStatus
	if err := json.Unmarshal(body, &health); err != nil {
		return fmt.Errorf("ylctl status: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if o.AsJSON {
		enc := json.NewEncoder(o.Out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(health); err != nil {
			return fmt.Errorf("ylctl status: encode JSON: %w", err)
		}
	} else {
		fmt.Fprintf(o.Out, "Control Plane : %s (v%s)\n", health.Status, health.ControlPlaneVersion)
		fmt.Fprintf(o.Out, "Cluster Nodes : %d/%d ready\n", health.NodesReady, health.NodesTotal)
		for _, node := range health.Nodes {
			fmt.Fprintf(
				o.Out,
				"  - %-16s state=%-9s version=v%s (%s/%s) sandboxes=%d endpoint=%s\n",
				node.NodeID,
				node.State,
				node.NodeVersion,
				node.OS,
				node.Arch,
				node.ActiveSandboxes,
				node.AdvertiseEndpoint,
			)
		}
		if health.Error != "" {
			fmt.Fprintf(o.Out, "Error         : %s\n", health.Error)
		}
	}

	if resp.StatusCode != http.StatusOK {
		return cmdutil.NewSilentExitError(2)
	}
	return nil
}
