package shimclient_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/containerd/ttrpc"

	shimv1 "github.com/loitder/yuling/api/gen/go/yuling/shim/v1"
	"github.com/loitder/yuling/internal/shimclient"
)

type fakeShimExt struct{}

func (fakeShimExt) GetShimInfo(context.Context, *shimv1.GetShimInfoRequest) (*shimv1.GetShimInfoResponse, error) {
	return &shimv1.GetShimInfoResponse{
		Info: &shimv1.ShimInfo{
			ShimVersion: "0.1.0",
			RuntimeId:   "io.containerd.yuling.v2",
			Os:          "linux",
			Arch:        "aarch64",
			DataDir:     "/var/lib/yuling",
			Healthy:     true,
		},
	}, nil
}

func (fakeShimExt) RunHostProbe(_ context.Context, req *shimv1.RunHostProbeRequest) (*shimv1.RunHostProbeResponse, error) {
	dir := req.GetDataDir()
	if dir == "" {
		dir = "/var/lib/yuling"
	}
	return &shimv1.RunHostProbeResponse{
		Report: &shimv1.HostProbeReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: dir,
			Checks: []*shimv1.ProbeCheck{
				{
					Name:   "kvm",
					Status: shimv1.ProbeStatus_PROBE_STATUS_PASS,
					Detail: "ok",
				},
			},
		},
	}, nil
}

func TestParseEndpointValidation(t *testing.T) {
	if _, err := shimclient.New(""); err == nil {
		t.Fatal("expected error for empty endpoint")
	}
	if _, err := shimclient.New("grpc://127.0.0.1:9090"); err == nil {
		t.Fatal("expected error for non-unix endpoint")
	}
	c, err := shimclient.New("/tmp/yl-shim.sock")
	if err != nil {
		t.Fatalf("New bare unix path: %v", err)
	}
	if c.Endpoint() != "unix:///tmp/yl-shim.sock" {
		t.Fatalf("unexpected normalized endpoint: %q", c.Endpoint())
	}
}

func TestTTRPCUnixRoundtrip(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "yl-shimclient-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "shim-ext.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatalf("ttrpc.NewServer: %v", err)
	}
	shimv1.RegisterShimExtServiceService(srv, fakeShimExt{})

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		_ = srv.Shutdown(context.Background())
	})

	client, err := shimclient.New("unix://" + sockPath)
	if err != nil {
		t.Fatalf("shimclient.New: %v", err)
	}

	callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer callCancel()

	info, err := client.ShimInfo(callCtx)
	if err != nil {
		t.Fatalf("ShimInfo: %v", err)
	}
	if info.GetRuntimeId() != "io.containerd.yuling.v2" || !info.GetHealthy() {
		t.Fatalf("unexpected ShimInfo: %+v", info)
	}

	report, err := client.HostProbe(callCtx, "/data/yuling")
	if err != nil {
		t.Fatalf("HostProbe: %v", err)
	}
	if report.GetDataDir() != "/data/yuling" || len(report.GetChecks()) != 1 {
		t.Fatalf("unexpected HostProbeReport: %+v", report)
	}
}
