package cmd_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/ylctl/cmd"
	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
	"github.com/loitder/yuling/pkg/version"
)

type fakeDoctorNode struct {
	nodev1.UnimplementedNodeServiceServer
	report *nodev1.DoctorReport
}

func (f *fakeDoctorNode) RunDoctor(context.Context, *nodev1.RunDoctorRequest) (*nodev1.RunDoctorResponse, error) {
	return &nodev1.RunDoctorResponse{Report: f.report}, nil
}

func startFakeNodeGRPC(t *testing.T, report *nodev1.DoctorReport) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "yl-cmd-*")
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
	nodev1.RegisterNodeServiceServer(srv, &fakeDoctorNode{report: report})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	return "unix://" + sockPath
}

func TestYlctlHelpAndVersion(t *testing.T) {
	streams, out, _ := cmdutil.NewTestIOStreams()
	root := cmd.NewYlctlCommand(streams)
	root.SetArgs([]string{"--help"})

	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected --help error: %v", err)
	}
	for _, want := range []string{"Basic Commands:", "Troubleshooting and Debugging Commands:", "status", "doctor", "version"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected help output to contain %q, got:\n%s", want, out.String())
		}
	}

	streams, out, _ = cmdutil.NewTestIOStreams()
	root = cmd.NewYlctlCommand(streams)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected version error: %v", err)
	}
	if strings.TrimSpace(out.String()) != version.Get().String("ylctl") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	streams, out, _ = cmdutil.NewTestIOStreams()
	root = cmd.NewYlctlCommand(streams)
	root.SetArgs([]string{"version", "--output", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected version --output json error: %v", err)
	}
	var info version.Info
	if err := json.Unmarshal(out.Bytes(), &info); err != nil {
		t.Fatalf("decode version JSON: %v", err)
	}
	if info.GitVersion != version.Short() {
		t.Fatalf("expected git_version %q, got %q", version.Short(), info.GitVersion)
	}

	streams, out, _ = cmdutil.NewTestIOStreams()
	root = cmd.NewYlctlCommand(streams)
	root.SetArgs([]string{"--version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("unexpected --version error: %v", err)
	}
	if strings.TrimSpace(out.String()) != version.Get().String("ylctl") {
		t.Fatalf("unexpected --version output: %q", out.String())
	}
}

func TestYlctlStatusHealthyAndDegraded(t *testing.T) {
	t.Run("healthy json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(apiserver.HealthStatus{
				ControlPlaneVersion: "0.1.0",
				Status:              "ok",
				NodesTotal:          1,
				NodesReady:          1,
				Nodes: []apiserver.NodeStatus{
					{
						NodeID:            "node-1",
						AdvertiseEndpoint: "unix:///tmp/ylet.sock",
						NodeVersion:       "0.1.0",
						OS:                "linux",
						Arch:              "aarch64",
						DataDir:           "/var/lib/yuling",
						State:             "ready",
						Healthy:           true,
					},
				},
			})
		}))
		defer srv.Close()

		streams, out, _ := cmdutil.NewTestIOStreams()
		root := cmd.NewYlctlCommand(streams)
		root.SetArgs([]string{"status", "--server", srv.URL, "--json"})

		if err := root.Execute(); err != nil {
			t.Fatalf("unexpected status error: %v", err)
		}
		var got apiserver.HealthStatus
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("decode status JSON: %v", err)
		}
		if got.Status != "ok" || got.NodesReady != 1 || len(got.Nodes) != 1 || !got.Nodes[0].Healthy {
			t.Fatalf("unexpected status payload: %+v", got)
		}
	})

	t.Run("degraded returns exit code 2", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(apiserver.HealthStatus{
				ControlPlaneVersion: "0.1.0",
				Status:              "degraded",
				NodesTotal:          0,
				NodesReady:          0,
				Nodes:               []apiserver.NodeStatus{},
				Error:               "no compute nodes registered",
			})
		}))
		defer srv.Close()

		streams, out, errOut := cmdutil.NewTestIOStreams()
		root := cmd.NewYlctlCommand(streams)
		root.SetArgs([]string{"status", "--server", srv.URL})

		err := root.Execute()
		if err == nil {
			t.Fatal("expected error for 503 healthz")
		}
		if code := cmdutil.HandleError(errOut, err); code != 2 {
			t.Fatalf("expected exit code 2, got %d", code)
		}
		if !strings.Contains(out.String(), "Control Plane : degraded") {
			t.Fatalf("expected degraded output, got:\n%s", out.String())
		}
		if errOut.Len() != 0 {
			t.Fatalf("expected silent exit error without stderr noise, got %q", errOut.String())
		}
	})
}

func TestYlctlDoctorHealthyAndUnhealthy(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		endpoint := startFakeNodeGRPC(t, &nodev1.DoctorReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: "/var/lib/yuling",
			Checks: []*nodev1.CheckItem{
				{
					Name:   "kvm",
					Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
					Detail: "/dev/kvm ok",
				},
			},
		})

		streams, out, _ := cmdutil.NewTestIOStreams()
		root := cmd.NewYlctlCommand(streams)
		root.SetArgs([]string{"doctor", "--node", endpoint})

		if err := root.Execute(); err != nil {
			t.Fatalf("unexpected doctor error: %v", err)
		}
		if !strings.Contains(out.String(), "[PASS] kvm") {
			t.Fatalf("expected PASS badge in output, got:\n%s", out.String())
		}
	})

	t.Run("unhealthy returns exit code 2", func(t *testing.T) {
		endpoint := startFakeNodeGRPC(t, &nodev1.DoctorReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: "/var/lib/yuling",
			Checks: []*nodev1.CheckItem{
				{
					Name:   "kvm",
					Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
					Detail: "/dev/kvm missing",
				},
			},
		})

		streams, out, errOut := cmdutil.NewTestIOStreams()
		root := cmd.NewYlctlCommand(streams)
		root.SetArgs([]string{"doctor", "--node", endpoint})

		err := root.Execute()
		if err == nil {
			t.Fatal("expected error for unhealthy doctor report")
		}
		if code := cmdutil.HandleError(errOut, err); code != 2 {
			t.Fatalf("expected exit code 2, got %d", code)
		}
		if !strings.Contains(out.String(), "[FAIL] kvm") {
			t.Fatalf("expected FAIL badge in output, got:\n%s", out.String())
		}
	})
}
