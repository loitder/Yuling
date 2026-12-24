// Package nodeclient implements a transport-agnostic gRPC client for Rust ylet
// compute nodes, supporting both local Unix domain sockets (single-host) and
// TCP/HTTP2 endpoints (multi-node clusters).
package nodeclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

const (
	// DefaultSocket is the default Unix domain socket path served by ylet.
	DefaultSocket = "/var/lib/yuling/run/ylet.sock"

	// DefaultEndpoint is the default URI used by single-host clients to dial ylet.
	DefaultEndpoint = "unix://" + DefaultSocket
)

// Client talks to a single ylet compute node over Node API v1 (gRPC).
type Client struct {
	endpoint string
	conn     *grpc.ClientConn
	rpc      nodev1.NodeServiceClient
}

// New constructs a Client targeting a ylet gRPC endpoint such as
// "unix:///var/lib/yuling/run/ylet.sock", "/var/lib/yuling/run/ylet.sock",
// "grpc://10.0.0.12:9090", or "10.0.0.12:9090".
func New(endpoint string) (*Client, error) {
	normalized, target, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, err
	}

	conn, err := grpc.NewClient(
		target,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, fmt.Errorf("create gRPC client for %q: %w", normalized, err)
	}

	return &Client{
		endpoint: normalized,
		conn:     conn,
		rpc:      nodev1.NewNodeServiceClient(conn),
	}, nil
}

func parseEndpoint(endpoint string) (normalized string, target string, err error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return "", "", errors.New("node endpoint must not be empty")
	}

	if strings.HasPrefix(trimmed, "/") {
		trimmed = "unix://" + trimmed
	}

	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		if sockPath == "" || !strings.HasPrefix(sockPath, "/") {
			return "", "", fmt.Errorf("unix socket endpoint %q must specify an absolute path", endpoint)
		}
		return trimmed, "unix://" + sockPath, nil
	}

	if strings.Contains(trimmed, "://") {
		parsed, parseErr := url.Parse(trimmed)
		if parseErr != nil {
			return "", "", fmt.Errorf("parse node endpoint %q: %w", endpoint, parseErr)
		}
		switch parsed.Scheme {
		case "grpc", "tcp":
			if parsed.Host == "" {
				return "", "", fmt.Errorf("node endpoint %q missing host", endpoint)
			}
			if _, _, splitErr := net.SplitHostPort(parsed.Host); splitErr != nil {
				return "", "", fmt.Errorf("node endpoint %q must include host:port: %w", endpoint, splitErr)
			}
			return parsed.Scheme + "://" + parsed.Host, "dns:///" + parsed.Host, nil
		default:
			return "", "", fmt.Errorf("unsupported node endpoint scheme %q (expected unix, grpc, or tcp)", parsed.Scheme)
		}
	}

	if _, _, splitErr := net.SplitHostPort(trimmed); splitErr != nil {
		return "", "", fmt.Errorf("invalid node endpoint %q (expected unix:///path or host:port): %w", endpoint, splitErr)
	}
	return "grpc://" + trimmed, "dns:///" + trimmed, nil
}

// Endpoint returns the normalized target endpoint string.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// Close releases the underlying gRPC client connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Info calls yuling.node.v1.NodeService/GetNodeInfo on ylet.
func (c *Client) Info(ctx context.Context) (*nodev1.NodeInfo, error) {
	resp, err := c.rpc.GetNodeInfo(ctx, &nodev1.GetNodeInfoRequest{})
	if err != nil {
		return nil, fmt.Errorf("ylet GetNodeInfo (%s): %w", c.endpoint, err)
	}
	if resp.GetInfo() == nil {
		return nil, fmt.Errorf("ylet GetNodeInfo (%s): empty NodeInfo payload", c.endpoint)
	}
	return resp.GetInfo(), nil
}

// Doctor calls yuling.node.v1.NodeService/RunDoctor on ylet.
func (c *Client) Doctor(ctx context.Context) (*nodev1.DoctorReport, error) {
	resp, err := c.rpc.RunDoctor(ctx, &nodev1.RunDoctorRequest{})
	if err != nil {
		return nil, fmt.Errorf("ylet RunDoctor (%s): %w", c.endpoint, err)
	}
	if resp.GetReport() == nil {
		return nil, fmt.Errorf("ylet RunDoctor (%s): empty DoctorReport payload", c.endpoint)
	}
	return resp.GetReport(), nil
}

// IsDoctorHealthy reports whether a DoctorReport has at least one check and zero hard failures.
func IsDoctorHealthy(report *nodev1.DoctorReport) bool {
	if report == nil || len(report.GetChecks()) == 0 {
		return false
	}
	for _, check := range report.GetChecks() {
		if check.GetStatus() == nodev1.CheckStatus_CHECK_STATUS_FAIL ||
			check.GetStatus() == nodev1.CheckStatus_CHECK_STATUS_UNSPECIFIED {
			return false
		}
	}
	return true
}
