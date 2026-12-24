package nodeclient_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
)

type stubNodeServer struct {
	nodev1.UnimplementedNodeServiceServer
	info   *nodev1.NodeInfo
	report *nodev1.DoctorReport
}

func (s *stubNodeServer) GetNodeInfo(context.Context, *nodev1.GetNodeInfoRequest) (*nodev1.GetNodeInfoResponse, error) {
	return &nodev1.GetNodeInfoResponse{Info: s.info}, nil
}

func (s *stubNodeServer) RunDoctor(context.Context, *nodev1.RunDoctorRequest) (*nodev1.RunDoctorResponse, error) {
	return &nodev1.RunDoctorResponse{Report: s.report}, nil
}

func TestUnixSocketRoundTrip(t *testing.T) {
	// Keep Unix socket path well under the 104-byte macOS sun_path limit.
	dir, err := os.MkdirTemp("/tmp", "yl-nc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := grpc.NewServer()
	nodev1.RegisterNodeServiceServer(srv, &stubNodeServer{
		info: &nodev1.NodeInfo{
			NodeVersion: "0.1.0",
			Os:          "linux",
			Arch:        "aarch64",
			DataDir:     "/var/lib/yuling",
			Healthy:     true,
		},
		report: &nodev1.DoctorReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: "/tmp",
			Checks: []*nodev1.CheckItem{
				{
					Name:   "storage_reflink",
					Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
					Detail: "ext4 unsupported",
				},
			},
		},
	})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	client, err := nodeclient.New("unix://" + sockPath)
	if err != nil {
		t.Fatalf("nodeclient.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	info, err := client.Info(context.Background())
	if err != nil {
		t.Fatalf("client.Info: %v", err)
	}
	if !info.GetHealthy() || info.GetArch() != "aarch64" {
		t.Fatalf("unexpected NodeInfo: %+v", info)
	}

	report, err := client.Doctor(context.Background())
	if err != nil {
		t.Fatalf("client.Doctor: %v", err)
	}
	if nodeclient.IsDoctorHealthy(report) {
		t.Fatalf("expected unhealthy report on CHECK_STATUS_FAIL, got %+v", report)
	}
}

func TestInvalidEndpointsRejected(t *testing.T) {
	for _, bad := range []string{
		"",
		"unix://relative/path.sock",
		"ftp://example.com",
		"http://127.0.0.1:9090",
		"grpc://",
		"grpc://missing-port",
	} {
		if _, err := nodeclient.New(bad); err == nil {
			t.Errorf("expected error for invalid endpoint %q", bad)
		}
	}
}
