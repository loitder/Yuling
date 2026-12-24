package ylet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/pkg/version"
)

// DefaultShutdownTimeout bounds graceful gRPC draining during daemon shutdown.
const DefaultShutdownTimeout = 5 * time.Second

// Config configures a Go ylet Node API v1 gRPC server.
type Config struct {
	ListenEndpoint   string
	DataDir          string
	ShutdownTimeout  time.Duration
	HostProber       HostProber
	ContainerdProber ContainerdProber
	ShimProber       ShimProber
}

// Server serves yuling.node.v1.NodeService over Unix domain sockets or TCP.
type Server struct {
	nodev1.UnimplementedNodeServiceServer
	cfg Config
}

// New constructs a Server from cfg, applying safe defaults where omitted.
func New(cfg Config) (*Server, error) {
	if cfg.HostProber == nil {
		return nil, errors.New("ylet: HostProber must not be nil")
	}
	if cfg.ContainerdProber == nil {
		return nil, errors.New("ylet: ContainerdProber must not be nil")
	}
	if cfg.ShimProber == nil {
		return nil, errors.New("ylet: ShimProber must not be nil")
	}
	if strings.TrimSpace(cfg.ListenEndpoint) == "" {
		cfg.ListenEndpoint = nodeclient.DefaultEndpoint
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		cfg.DataDir = DefaultDataDir
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = DefaultShutdownTimeout
	}

	return &Server{cfg: cfg}, nil
}

// RunDoctorReport executes all host, containerd, and yl-shim readiness checks.
func (s *Server) RunDoctorReport(ctx context.Context) *nodev1.DoctorReport {
	hostOS, hostArch := fallbackHostOSArch()
	report := &nodev1.DoctorReport{
		Os:      hostOS,
		Arch:    hostArch,
		DataDir: s.cfg.DataDir,
	}

	hostReport, err := s.cfg.HostProber.ProbeHost(ctx, s.cfg.DataDir)
	if err != nil {
		report.Checks = append(report.Checks, &nodev1.CheckItem{
			Name:   "host_probe",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: err.Error(),
		})
	} else {
		if hostReport.GetOs() != "" {
			report.Os = hostReport.GetOs()
		}
		if hostReport.GetArch() != "" {
			report.Arch = hostReport.GetArch()
		}
		if hostReport.GetDataDir() != "" {
			report.DataDir = hostReport.GetDataDir()
		}
		for _, c := range hostReport.GetChecks() {
			report.Checks = append(report.Checks, &nodev1.CheckItem{
				Name:   c.GetName(),
				Status: mapProbeStatus(c.GetStatus()),
				Detail: c.GetDetail(),
			})
		}
	}

	report.Checks = append(report.Checks, s.cfg.ContainerdProber.CheckContainerd(ctx))
	report.Checks = append(report.Checks, s.cfg.ShimProber.CheckShim(ctx))
	return report
}

// GetNodeInfo implements yuling.node.v1.NodeService/GetNodeInfo.
func (s *Server) GetNodeInfo(ctx context.Context, _ *nodev1.GetNodeInfoRequest) (*nodev1.GetNodeInfoResponse, error) {
	report := s.RunDoctorReport(ctx)
	return &nodev1.GetNodeInfoResponse{
		Info: &nodev1.NodeInfo{
			NodeVersion:     version.Short(),
			Os:              report.GetOs(),
			Arch:            report.GetArch(),
			DataDir:         s.cfg.DataDir,
			Healthy:         nodeclient.IsDoctorHealthy(report),
			ActiveSandboxes: 0,
		},
	}, nil
}

// RunDoctor implements yuling.node.v1.NodeService/RunDoctor.
func (s *Server) RunDoctor(ctx context.Context, _ *nodev1.RunDoctorRequest) (*nodev1.RunDoctorResponse, error) {
	return &nodev1.RunDoctorResponse{
		Report: s.RunDoctorReport(ctx),
	}, nil
}

// Run binds the configured Unix or TCP endpoint, serves Node API v1 gRPC, and
// shuts down gracefully when ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	ln, normalized, cleanup, err := listenEndpoint(s.cfg.ListenEndpoint)
	if err != nil {
		return err
	}
	defer cleanup()

	grpcServer := grpc.NewServer()
	nodev1.RegisterNodeServiceServer(grpcServer, s)

	errCh := make(chan error, 1)
	go func() {
		log.Printf(
			"ylet %s listening on %s (data_dir=%s, protocol=grpc/yuling.node.v1.NodeService)",
			version.Short(),
			normalized,
			s.cfg.DataDir,
		)
		if serveErr := grpcServer.Serve(ln); serveErr != nil {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr := <-errCh:
		return serveErr
	case <-ctx.Done():
		done := make(chan struct{})
		go func() {
			grpcServer.GracefulStop()
			close(done)
		}()

		timer := time.NewTimer(s.cfg.ShutdownTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			grpcServer.Stop()
		}
		return nil
	}
}

func listenEndpoint(endpoint string) (net.Listener, string, func(), error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return nil, "", nil, errors.New("listen endpoint must not be empty")
	}
	if strings.HasPrefix(trimmed, "/") {
		trimmed = "unix://" + trimmed
	}

	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		if sockPath == "" || !strings.HasPrefix(sockPath, "/") {
			return nil, "", nil, fmt.Errorf("unix listen endpoint %q must be an absolute path", endpoint)
		}
		if err := prepareUnixSocket(sockPath); err != nil {
			return nil, "", nil, err
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, "", nil, fmt.Errorf("bind Unix socket %s: %w", sockPath, err)
		}
		if err := os.Chmod(sockPath, 0o660); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, "", nil, fmt.Errorf("chmod Unix socket %s: %w", sockPath, err)
		}
		cleanup := func() {
			_ = ln.Close()
			_ = os.Remove(sockPath)
		}
		return ln, trimmed, cleanup, nil
	}

	hostPort := trimmed
	scheme := "grpc"
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return nil, "", nil, fmt.Errorf("parse listen endpoint %q: %w", endpoint, err)
		}
		switch parsed.Scheme {
		case "grpc", "tcp":
			scheme = parsed.Scheme
			hostPort = parsed.Host
		default:
			return nil, "", nil, fmt.Errorf("unsupported listen scheme %q (expected unix, grpc, or tcp)", parsed.Scheme)
		}
	}
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		return nil, "", nil, fmt.Errorf("invalid TCP listen endpoint %q: %w", endpoint, err)
	}

	ln, err := net.Listen("tcp", hostPort)
	if err != nil {
		return nil, "", nil, fmt.Errorf("bind TCP listener %s: %w", hostPort, err)
	}
	cleanup := func() { _ = ln.Close() }
	return ln, scheme + "://" + hostPort, cleanup, nil
}

func prepareUnixSocket(sockPath string) error {
	parent := filepath.Dir(sockPath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create socket parent directory %s: %w", parent, err)
	}
	info, err := os.Lstat(sockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat existing path %s: %w", sockPath, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove non-socket file at %s", sockPath)
	}
	if err := os.Remove(sockPath); err != nil {
		return fmt.Errorf("remove stale socket %s: %w", sockPath, err)
	}
	return nil
}
