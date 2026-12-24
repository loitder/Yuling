// Package shimclient implements a ttrpc-over-UDS client for the Rust yl-shim
// (containerd-shim-yuling-v2) extension contract (yuling.shim.v1.ShimExtService).
package shimclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/containerd/ttrpc"

	shimv1 "github.com/loitder/yuling/api/gen/go/yuling/shim/v1"
)

const (
	// DefaultSocket is the default Unix domain socket path for standalone yl-shim diagnostics.
	DefaultSocket = "/var/lib/yuling/run/yl-shim.sock"

	// DefaultEndpoint is the default URI used to dial a standalone yl-shim extension socket.
	DefaultEndpoint = "unix://" + DefaultSocket
)

// Client talks to a Rust yl-shim instance over ttrpc on a Unix domain socket.
type Client struct {
	endpoint   string
	socketPath string
}

// New constructs a Client targeting a Unix domain socket endpoint such as
// "unix:///var/lib/yuling/run/yl-shim.sock" or "/var/lib/yuling/run/yl-shim.sock".
func New(endpoint string) (*Client, error) {
	normalized, sockPath, err := parseUnixEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	return &Client{
		endpoint:   normalized,
		socketPath: sockPath,
	}, nil
}

func parseUnixEndpoint(endpoint string) (normalized, sockPath string, err error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return "", "", errors.New("shim endpoint must not be empty")
	}
	if strings.HasPrefix(trimmed, "/") {
		return "unix://" + trimmed, trimmed, nil
	}
	if strings.HasPrefix(trimmed, "unix://") {
		path := strings.TrimPrefix(trimmed, "unix://")
		if path == "" || !strings.HasPrefix(path, "/") {
			return "", "", fmt.Errorf("shim unix endpoint %q must specify an absolute path", endpoint)
		}
		return trimmed, path, nil
	}
	return "", "", fmt.Errorf("unsupported shim endpoint %q (expected unix:///abs/path)", endpoint)
}

// Endpoint returns the normalized unix:// endpoint URI.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// ShimInfo calls yuling.shim.v1.ShimExtService/GetShimInfo over ttrpc.
func (c *Client) ShimInfo(ctx context.Context) (*shimv1.ShimInfo, error) {
	tc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tc.Close() }()

	resp, err := shimv1.NewShimExtServiceClient(tc).GetShimInfo(ctx, &shimv1.GetShimInfoRequest{})
	if err != nil {
		return nil, fmt.Errorf("yl-shim GetShimInfo (%s): %w", c.endpoint, err)
	}
	if resp.GetInfo() == nil {
		return nil, fmt.Errorf("yl-shim GetShimInfo (%s): empty ShimInfo payload", c.endpoint)
	}
	return resp.GetInfo(), nil
}

// HostProbe calls yuling.shim.v1.ShimExtService/RunHostProbe over ttrpc.
func (c *Client) HostProbe(ctx context.Context, dataDir string) (*shimv1.HostProbeReport, error) {
	tc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tc.Close() }()

	resp, err := shimv1.NewShimExtServiceClient(tc).RunHostProbe(ctx, &shimv1.RunHostProbeRequest{
		DataDir: dataDir,
	})
	if err != nil {
		return nil, fmt.Errorf("yl-shim RunHostProbe (%s): %w", c.endpoint, err)
	}
	if resp.GetReport() == nil {
		return nil, fmt.Errorf("yl-shim RunHostProbe (%s): empty HostProbeReport payload", c.endpoint)
	}
	return resp.GetReport(), nil
}

func (c *Client) dial(ctx context.Context) (*ttrpc.Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial yl-shim ttrpc (%s): %w", c.endpoint, err)
	}
	return ttrpc.NewClient(conn), nil
}
