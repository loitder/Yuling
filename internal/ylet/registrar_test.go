package ylet_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/internal/ylet"
)

func TestRegistrarRegistersHeartbeatsReregistersAndDeregisters(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "yl-reg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	clusterSock := filepath.Join(dir, "cluster.sock")

	masterSvc, err := master.New(master.Config{
		HeartbeatInterval: 1 * time.Second,
		NodeLeaseTTL:      5 * time.Second,
	})
	if err != nil {
		t.Fatalf("master.New: %v", err)
	}
	t.Cleanup(func() { _ = masterSvc.Close() })

	clusterSrv, err := master.NewClusterGRPCServer(master.ClusterGRPCConfig{
		ListenEndpoint: "unix://" + clusterSock,
		Service:        masterSvc,
	})
	if err != nil {
		t.Fatalf("NewClusterGRPCServer: %v", err)
	}

	srvCtx, srvCancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() { srvDone <- clusterSrv.Run(srvCtx) }()
	t.Cleanup(func() {
		srvCancel()
		<-srvDone
	})

	waitUntil(t, 3*time.Second, func() bool {
		_, statErr := os.Stat(clusterSock)
		return statErr == nil
	}, "cluster gRPC socket did not appear")

	var activeSandboxes atomic.Uint32
	activeSandboxes.Store(2)

	reg, err := ylet.NewRegistrar(ylet.RegistrarConfig{
		MasterEndpoint:    "unix://" + clusterSock,
		NodeID:            "node-alpha",
		AdvertiseEndpoint: "unix:///tmp/node-alpha.sock",
		DataDir:           "/var/lib/yuling",
		RetryInterval:     100 * time.Millisecond,
		Snapshot: func(context.Context) ylet.NodeSnapshot {
			return ylet.NodeSnapshot{
				OS:              "linux",
				Arch:            "aarch64",
				Healthy:         true,
				ActiveSandboxes: activeSandboxes.Load(),
			}
		},
	})
	if err != nil {
		t.Fatalf("NewRegistrar: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	regCtx, regCancel := context.WithCancel(context.Background())
	regDone := make(chan struct{})
	go func() {
		reg.Run(regCtx)
		close(regDone)
	}()

	// 1. Node registers actively and becomes Ready.
	waitUntil(t, 3*time.Second, func() bool {
		rec, ok, _ := masterSvc.GetNode(context.Background(), "node-alpha")
		return ok && rec.State == master.NodeStateReady && rec.ActiveSandboxes == 2
	}, "node-alpha did not register")

	// 2. Simulate master restart (registry cleared) -> next heartbeat triggers auto re-registration.
	activeSandboxes.Store(5)
	if err := masterSvc.DeregisterNode(context.Background(), "node-alpha"); err != nil {
		t.Fatalf("simulate registry loss: %v", err)
	}
	waitUntil(t, 4*time.Second, func() bool {
		rec, ok, _ := masterSvc.GetNode(context.Background(), "node-alpha")
		return ok && rec.State == master.NodeStateReady && rec.ActiveSandboxes == 5
	}, "node-alpha did not auto re-register after registry loss")

	// 3. Graceful shutdown deregisters node immediately.
	regCancel()
	<-regDone

	_, ok, err := masterSvc.GetNode(context.Background(), "node-alpha")
	if err != nil || ok {
		t.Fatalf("expected node-alpha to be deregistered on shutdown, got ok=%v err=%v", ok, err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal(msg)
}
