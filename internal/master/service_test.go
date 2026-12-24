package master_test

import (
	"context"
	"errors"
	"testing"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/master"
)

type fakeNode struct {
	endpoint string
	info     *nodev1.NodeInfo
	report   *nodev1.DoctorReport
	err      error
}

func (f *fakeNode) Endpoint() string { return f.endpoint }
func (f *fakeNode) Info(_ context.Context) (*nodev1.NodeInfo, error) {
	return f.info, f.err
}
func (f *fakeNode) Doctor(_ context.Context) (*nodev1.DoctorReport, error) {
	return f.report, f.err
}

func TestNewRejectsNilPrimaryNode(t *testing.T) {
	if _, err := master.New(master.Config{}); err == nil {
		t.Fatal("expected error when PrimaryNode is nil")
	}
}

func TestServiceDelegatesToPrimaryNode(t *testing.T) {
	wantInfo := &nodev1.NodeInfo{
		NodeVersion: "0.1.0",
		Os:          "linux",
		Arch:        "aarch64",
		Healthy:     true,
	}
	wantReport := &nodev1.DoctorReport{
		Os:   "linux",
		Arch: "aarch64",
	}

	svc, err := master.New(master.Config{
		PrimaryNode: &fakeNode{
			endpoint: "unix:///var/lib/yuling/run/ylet.sock",
			info:     wantInfo,
			report:   wantReport,
		},
	})
	if err != nil {
		t.Fatalf("master.New: %v", err)
	}

	if got := svc.PrimaryNodeEndpoint(); got != "unix:///var/lib/yuling/run/ylet.sock" {
		t.Fatalf("unexpected endpoint: %q", got)
	}

	info, err := svc.GetPrimaryNodeInfo(context.Background())
	if err != nil {
		t.Fatalf("GetPrimaryNodeInfo: %v", err)
	}
	if info != wantInfo {
		t.Fatalf("unexpected info: got %+v, want %+v", info, wantInfo)
	}

	report, err := svc.RunPrimaryNodeDoctor(context.Background())
	if err != nil {
		t.Fatalf("RunPrimaryNodeDoctor: %v", err)
	}
	if report != wantReport {
		t.Fatalf("unexpected report: got %+v, want %+v", report, wantReport)
	}
}

func TestServicePropagatesNodeErrors(t *testing.T) {
	wantErr := errors.New("node unavailable")
	svc, err := master.New(master.Config{
		PrimaryNode: &fakeNode{
			endpoint: "unix:///tmp/missing.sock",
			err:      wantErr,
		},
	})
	if err != nil {
		t.Fatalf("master.New: %v", err)
	}

	if _, err := svc.GetPrimaryNodeInfo(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	if _, err := svc.RunPrimaryNodeDoctor(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
}
