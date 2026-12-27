package master_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/master"
)

type fakeBackend struct {
	endpoint string
	report   *nodev1.DoctorReport
	closed   atomic.Bool
}

func (f *fakeBackend) Endpoint() string { return f.endpoint }
func (f *fakeBackend) Info(_ context.Context) (*nodev1.NodeInfo, error) {
	return &nodev1.NodeInfo{Healthy: true}, nil
}
func (f *fakeBackend) Doctor(_ context.Context) (*nodev1.DoctorReport, error) {
	return f.report, nil
}
func (f *fakeBackend) Close() error {
	f.closed.Store(true)
	return nil
}

func TestRegistryLeaseLifecycleAndClientPoolDrift(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		var created []*fakeBackend
		pool := master.NewClientPool(func(endpoint string) (master.NodeBackend, error) {
			b := &fakeBackend{
				endpoint: endpoint,
				report: &nodev1.DoctorReport{
					Os:      "linux",
					Arch:    "aarch64",
					DataDir: "/var/lib/yuling",
					Checks: []*nodev1.CheckItem{
						{Name: "kvm", Status: nodev1.CheckStatus_CHECK_STATUS_PASS, Detail: endpoint},
					},
				},
			}
			created = append(created, b)
			return b, nil
		})

		svc, err := master.New(master.Config{
			ClientPool:        pool,
			HeartbeatInterval: 5 * time.Second,
			NodeLeaseTTL:      15 * time.Second,
		})
		if err != nil {
			t.Fatalf("master.New: %v", err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		// Unknown node heartbeat asks node to re-register.
		rereg, err := svc.HeartbeatNode(ctx, master.HeartbeatUpdate{NodeID: "node-1", Healthy: true})
		if err != nil || !rereg {
			t.Fatalf("expected reregister_required=true for unknown node, got rereg=%v err=%v", rereg, err)
		}

		// Register node-1.
		if err := svc.RegisterNode(ctx, master.NodeRecord{
			NodeID:            "node-1",
			AdvertiseEndpoint: "grpc://10.0.1.11:9090",
			NodeVersion:       "0.1.0",
			OS:                "linux",
			Arch:              "aarch64",
			DataDir:           "/var/lib/yuling",
			Healthy:           true,
		}); err != nil {
			t.Fatalf("RegisterNode: %v", err)
		}

		// RunNodeDoctor dials lazily and reuses pooled client.
		rep1, err := svc.RunNodeDoctor(ctx, "node-1")
		if err != nil || len(created) != 1 || rep1.GetChecks()[0].GetDetail() != "grpc://10.0.1.11:9090" {
			t.Fatalf("unexpected first doctor call: rep=%+v created=%d err=%v", rep1, len(created), err)
		}
		if _, err := svc.RunNodeDoctor(ctx, "node-1"); err != nil || len(created) != 1 {
			t.Fatalf("expected pooled client reuse, created=%d err=%v", len(created), err)
		}

		// Advance virtual bubble clock 5s; heartbeat with drifted IP replaces old pooled client.
		time.Sleep(5 * time.Second)
		rereg, err = svc.HeartbeatNode(ctx, master.HeartbeatUpdate{
			NodeID:            "node-1",
			Healthy:           true,
			ActiveSandboxes:   3,
			AdvertiseEndpoint: "grpc://10.0.1.22:9090",
		})
		if err != nil || rereg {
			t.Fatalf("unexpected heartbeat result: rereg=%v err=%v", rereg, err)
		}
		rep2, err := svc.RunNodeDoctor(ctx, "node-1")
		if err != nil || len(created) != 2 || !created[0].closed.Load() || rep2.GetChecks()[0].GetDetail() != "grpc://10.0.1.22:9090" {
			t.Fatalf("expected pool replacement on endpoint drift: created=%d closed0=%v rep=%+v err=%v", len(created), created[0].closed.Load(), rep2, err)
		}

		// Advance virtual bubble clock past lease TTL -> node becomes Down in 0ms wall time.
		time.Sleep(20 * time.Second)
		rec, ok, err := svc.GetNode(ctx, "node-1")
		if err != nil || !ok || rec.State != master.NodeStateDown || rec.Healthy {
			t.Fatalf("expected node-1 to expire to down, got %+v ok=%v err=%v", rec, ok, err)
		}

		// Deregister evicts client and removes node.
		if err := svc.DeregisterNode(ctx, "node-1"); err != nil {
			t.Fatalf("DeregisterNode: %v", err)
		}
		if !created[1].closed.Load() {
			t.Fatal("expected DeregisterNode to close pooled client")
		}
		if _, err := svc.RunNodeDoctor(ctx, "node-1"); !errors.Is(err, master.ErrNodeNotFound) {
			t.Fatalf("expected ErrNodeNotFound after deregister, got %v", err)
		}
	})
}
