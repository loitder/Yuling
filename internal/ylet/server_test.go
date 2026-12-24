package ylet_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	shimv1 "github.com/loitder/yuling/api/gen/go/yuling/shim/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet"
)

type fakeHostProber struct {
	report *shimv1.HostProbeReport
	err    error
}

func (f *fakeHostProber) ProbeHost(_ context.Context, _ string) (*shimv1.HostProbeReport, error) {
	return f.report, f.err
}

type fakeContainerdProber struct {
	item *nodev1.CheckItem
}

func (f *fakeContainerdProber) CheckContainerd(_ context.Context) *nodev1.CheckItem {
	return f.item
}

type fakeShimProber struct {
	item *nodev1.CheckItem
}

func (f *fakeShimProber) CheckShim(_ context.Context) *nodev1.CheckItem {
	return f.item
}

func TestServerUnixRoundtripHealthyAndCleanup(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "yl-ylet-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "ylet.sock")
	srv, err := ylet.New(ylet.Config{
		ListenEndpoint: "unix://" + sockPath,
		DataDir:        dir,
		HostProber: &fakeHostProber{
			report: &shimv1.HostProbeReport{
				Os:      "linux",
				Arch:    "aarch64",
				DataDir: dir,
				Checks: []*shimv1.ProbeCheck{
					{
						Name:   "kvm",
						Status: shimv1.ProbeStatus_PROBE_STATUS_PASS,
						Detail: "KVM API v12 ok",
					},
				},
			},
		},
		ContainerdProber: &fakeContainerdProber{
			item: &nodev1.CheckItem{
				Name:   "containerd",
				Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
				Detail: "containerd v2.2 ok",
			},
		},
		ShimProber: &fakeShimProber{
			item: &nodev1.CheckItem{
				Name:   "yl_shim",
				Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
				Detail: "io.containerd.yuling.v2 ready",
			},
		},
	})
	if err != nil {
		t.Fatalf("ylet.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(sockPath); statErr == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	client, err := nodeclient.New("unix://" + sockPath)
	if err != nil {
		t.Fatalf("nodeclient.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer callCancel()

	info, err := client.Info(callCtx)
	if err != nil {
		t.Fatalf("client.Info: %v", err)
	}
	if !info.GetHealthy() || info.GetArch() != "aarch64" || info.GetDataDir() != dir {
		t.Fatalf("unexpected NodeInfo: %+v", info)
	}

	report, err := client.Doctor(callCtx)
	if err != nil {
		t.Fatalf("client.Doctor: %v", err)
	}
	if !nodeclient.IsDoctorHealthy(report) || len(report.GetChecks()) != 3 {
		t.Fatalf("unexpected DoctorReport: %+v", report)
	}

	cancel()
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("server shutdown error: %v", runErr)
	}
	if _, statErr := os.Stat(sockPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected socket to be removed on shutdown, got err=%v", statErr)
	}
}

func TestRunDoctorReportMarksFailureWhenHostProbeErrors(t *testing.T) {
	srv, err := ylet.New(ylet.Config{
		DataDir: "/var/lib/yuling",
		HostProber: &fakeHostProber{
			err: errors.New("shim ttrpc unreachable"),
		},
		ContainerdProber: &fakeContainerdProber{
			item: &nodev1.CheckItem{
				Name:   "containerd",
				Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
				Detail: "ok",
			},
		},
		ShimProber: &fakeShimProber{
			item: &nodev1.CheckItem{
				Name:   "yl_shim",
				Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
				Detail: "missing",
			},
		},
	})
	if err != nil {
		t.Fatalf("ylet.New: %v", err)
	}

	report := srv.RunDoctorReport(context.Background())
	if nodeclient.IsDoctorHealthy(report) {
		t.Fatalf("expected unhealthy doctor report, got %+v", report)
	}
}
