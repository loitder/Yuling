package registrar_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/ylet/registrar"
	masterbiz "github.com/loitder/yuling/internal/ylmaster/biz"
	mastergrpc "github.com/loitder/yuling/internal/ylmaster/handler/grpc"
	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/internal/ylmaster/store/memory"
	"github.com/loitder/yuling/pkg/grpcx"
	"github.com/loitder/yuling/pkg/options"
	pkgserver "github.com/loitder/yuling/pkg/server"
)

func TestRegistrarRegistersHeartbeatsReregistersAndDeregisters(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "yl-reg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	clusterSock := filepath.Join(dir, "cluster.sock")

	ds := memory.NewStore(5 * time.Second)
	b, err := masterbiz.NewBiz(ds, masterbiz.Config{
		HeartbeatInterval: 1 * time.Second,
		NodeLeaseTTL:      5 * time.Second,
	})
	if err != nil {
		t.Fatalf("masterbiz.NewBiz: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })

	clusterHandler, err := mastergrpc.NewHandler(b)
	if err != nil {
		t.Fatalf("mastergrpc.NewHandler: %v", err)
	}
	clusterSrv, err := pkgserver.NewGRPCServer(
		&options.GRPCOptions{
			Network: "unix",
			Addr:    clusterSock,
			Timeout: 5 * time.Second,
		},
		grpcx.DefaultServerOptions(),
		func(reg grpc.ServiceRegistrar) {
			masterv1.RegisterClusterServiceServer(reg, clusterHandler)
		},
	)
	if err != nil {
		t.Fatalf("NewGRPCServer: %v", err)
	}
	if _, err := clusterSrv.Listen(); err != nil {
		t.Fatalf("clusterSrv.Listen: %v", err)
	}

	srvCtx, srvCancel := context.WithCancel(t.Context())
	srvDone := make(chan error, 1)
	go func() { srvDone <- pkgserver.Serve(srvCtx, clusterSrv) }()
	t.Cleanup(func() {
		srvCancel()
		<-srvDone
	})

	var activeSandboxes atomic.Uint32
	activeSandboxes.Store(2)

	reg, err := registrar.New(registrar.Config{
		MasterEndpoint:    "unix://" + clusterSock,
		NodeID:            "node-alpha",
		AdvertiseEndpoint: "unix:///tmp/node-alpha.sock",
		DataDir:           "/var/lib/yuling",
		RetryInterval:     100 * time.Millisecond,
		Snapshot: func(context.Context) registrar.NodeSnapshot {
			return registrar.NodeSnapshot{
				OS:              "linux",
				Arch:            "aarch64",
				Healthy:         true,
				ActiveSandboxes: activeSandboxes.Load(),
			}
		},
	})
	if err != nil {
		t.Fatalf("registrar.New: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	regCtx, regCancel := context.WithCancel(t.Context())
	regDone := make(chan struct{})
	go func() {
		reg.Run(regCtx)
		close(regDone)
	}()
	t.Cleanup(func() {
		regCancel()
		<-regDone
	})

	// 1. Node registers actively and becomes Ready.
	waitUntil(t, 3*time.Second, func() bool {
		rec, ok, _ := b.Nodes().Get(t.Context(), "node-alpha")
		return ok && rec.State == model.NodeStateReady && rec.ActiveSandboxes == 2
	}, "node-alpha did not register")

	// 2. Simulate master restart (store cleared) -> next heartbeat triggers auto re-registration.
	activeSandboxes.Store(5)
	if err := b.Nodes().Deregister(t.Context(), "node-alpha"); err != nil {
		t.Fatalf("simulate store loss: %v", err)
	}
	waitUntil(t, 4*time.Second, func() bool {
		rec, ok, _ := b.Nodes().Get(t.Context(), "node-alpha")
		return ok && rec.State == model.NodeStateReady && rec.ActiveSandboxes == 5
	}, "node-alpha did not auto re-register after store loss")

	// 3. Graceful shutdown deregisters node immediately.
	regCancel()
	<-regDone

	_, ok, err := b.Nodes().Get(t.Context(), "node-alpha")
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
