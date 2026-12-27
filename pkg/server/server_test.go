package server_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/loitder/yuling/pkg/options"
	"github.com/loitder/yuling/pkg/server"
)

func newTestUnixGRPC(t *testing.T, sockPath string) *server.GRPCServer {
	t.Helper()
	srv, err := server.NewGRPCServer(
		&options.GRPCOptions{Network: "unix", Addr: sockPath, Timeout: 5 * time.Second},
		nil,
		func(grpc.ServiceRegistrar) {},
	)
	if err != nil {
		t.Fatalf("NewGRPCServer(%q): %v", sockPath, err)
	}
	return srv
}

func TestUnixSocketSafety(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("/tmp", "yl-srv-ln-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// 1. Refuses to delete a regular non-socket file.
	regularFile := filepath.Join(dir, "not-a-socket")
	if err := os.WriteFile(regularFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := newTestUnixGRPC(t, regularFile).Listen(); err == nil {
		t.Fatal("expected Listen to refuse removing regular file")
	}

	// 2. Refuses to unlink an actively listening Unix socket.
	activeSock := filepath.Join(dir, "sub", "active.sock")
	srv1 := newTestUnixGRPC(t, activeSock)
	if _, err := srv1.Listen(); err != nil {
		t.Fatalf("srv1.Listen: %v", err)
	}

	if _, err := newTestUnixGRPC(t, activeSock).Listen(); !errors.Is(err, server.ErrSocketInUse) {
		t.Fatalf("expected active socket collision error, got %v", err)
	}
	if _, err := os.Lstat(activeSock); err != nil {
		t.Fatalf("active socket should remain intact after collision, got %v", err)
	}
	if err := srv1.GracefulStop(t.Context()); err != nil {
		t.Fatalf("srv1.GracefulStop: %v", err)
	}
	if _, err := os.Lstat(activeSock); !os.IsNotExist(err) {
		t.Fatalf("expected socket file removed after stop, got err=%v", err)
	}

	// 3. Replaces a stale Unix socket left behind by an ungraceful exit.
	staleSock := filepath.Join(dir, "stale.sock")
	rawLn, err := net.Listen("unix", staleSock)
	if err != nil {
		t.Fatalf("raw net.Listen: %v", err)
	}
	rawLn.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = rawLn.Close()

	srv2 := newTestUnixGRPC(t, staleSock)
	if _, err := srv2.Listen(); err != nil {
		t.Fatalf("Listen over stale socket: %v", err)
	}
	_ = srv2.GracefulStop(t.Context())
}

func TestHTTPServerGracefulAndForcedShutdown(t *testing.T) {
	t.Parallel()

	t.Run("drains in-flight request within shutdown budget", func(t *testing.T) {
		t.Parallel()

		reqStarted := make(chan struct{})
		releaseReq := make(chan struct{})

		mux := http.NewServeMux()
		mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
			close(reqStarted)
			<-releaseReq
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("drained"))
		})

		httpSrv, err := server.NewHTTPServer(
			&options.InsecureServingOptions{Addr: "127.0.0.1:0", Timeout: 5 * time.Second},
			mux,
		)
		if err != nil {
			t.Fatalf("NewHTTPServer: %v", err)
		}
		addr, err := httpSrv.Listen()
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		serveDone := make(chan error, 1)
		go func() { serveDone <- server.Serve(ctx, httpSrv) }()

		client := &http.Client{Timeout: 3 * time.Second}
		respCh := make(chan *http.Response, 1)
		errCh := make(chan error, 1)
		go func() {
			resp, reqErr := client.Get("http://" + addr.String() + "/slow")
			if reqErr != nil {
				errCh <- reqErr
				return
			}
			respCh <- resp
		}()

		<-reqStarted
		cancel()
		close(releaseReq)

		select {
		case reqErr := <-errCh:
			t.Fatalf("in-flight request failed during graceful drain: %v", reqErr)
		case resp := <-respCh:
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(body) != "drained" {
				t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
			}
		}
		if err := <-serveDone; err != nil {
			t.Fatalf("Serve returned unexpected error: %v", err)
		}
	})

	t.Run("forces close when streaming request exceeds shutdown deadline", func(t *testing.T) {
		t.Parallel()

		reqStarted := make(chan struct{})
		handlerDone := make(chan struct{})

		mux := http.NewServeMux()
		mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(reqStarted)
			<-r.Context().Done()
		})

		httpSrv, err := server.NewHTTPServer(
			&options.InsecureServingOptions{Addr: "127.0.0.1:0", Timeout: 5 * time.Second},
			mux,
		)
		if err != nil {
			t.Fatalf("NewHTTPServer: %v", err)
		}
		addr, err := httpSrv.Listen()
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}

		runDone := make(chan error, 1)
		go func() { runDone <- httpSrv.Run() }()

		client := &http.Client{Timeout: 3 * time.Second}
		go func() {
			resp, reqErr := client.Get("http://" + addr.String() + "/stream")
			if reqErr == nil {
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
		}()

		<-reqStarted
		stopCtx, stopCancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer stopCancel()
		if err := httpSrv.GracefulStop(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline exceeded on streaming stop, got %v", err)
		}

		select {
		case err := <-runDone:
			if err != nil {
				t.Fatalf("Run returned unexpected error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run hung instead of exiting after forced Close")
		}
		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("streaming handler did not observe connection close")
		}
	})
}

func TestGRPCServerHealthAndUnixCleanup(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("/tmp", "yl-srv-grpc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "grpc.sock")
	grpcSrv := newTestUnixGRPC(t, sockPath)
	if _, err := grpcSrv.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(ctx, grpcSrv) }()

	conn, err := grpc.NewClient("unix://"+sockPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	checkCtx, checkCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer checkCancel()
	resp, err := grpc_health_v1.NewHealthClient(conn).Check(checkCtx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health Check: %v", err)
	}
	if resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("health status = %v, want SERVING", resp.GetStatus())
	}

	_ = conn.Close()
	cancel()
	if err := <-serveDone; err != nil {
		t.Fatalf("Serve returned unexpected error: %v", err)
	}
	if _, err := os.Lstat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected gRPC unix socket removed on shutdown, got err=%v", err)
	}
}

type fakeServer struct {
	runFn   func(stop <-chan struct{}) error
	stopped atomic.Bool
	once    sync.Once
	stopCh  chan struct{}
}

func newFakeServer(runFn func(stop <-chan struct{}) error) *fakeServer {
	return &fakeServer{runFn: runFn, stopCh: make(chan struct{})}
}

func (f *fakeServer) Run() error { return f.runFn(f.stopCh) }
func (f *fakeServer) GracefulStop(context.Context) error {
	f.stopped.Store(true)
	f.once.Do(func() { close(f.stopCh) })
	return nil
}

func TestServeFailFastRollbackAndCoordinatedStop(t *testing.T) {
	t.Parallel()

	t.Run("rolls back bound listener if sibling bind fails", func(t *testing.T) {
		t.Parallel()

		dir, err := os.MkdirTemp("/tmp", "yl-srv-rb-*")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })

		goodSock := filepath.Join(dir, "good.sock")
		badFile := filepath.Join(dir, "regular-file")
		if err := os.WriteFile(badFile, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		err = server.Serve(t.Context(), newTestUnixGRPC(t, goodSock), newTestUnixGRPC(t, badFile))
		if err == nil {
			t.Fatal("expected bind failure")
		}
		if _, statErr := os.Lstat(goodSock); !os.IsNotExist(statErr) {
			t.Fatalf("expected rolled-back socket %s to be removed, got %v", goodSock, statErr)
		}
	})

	t.Run("stops sibling when one server fails or exits early", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("accept boom")
		failing := newFakeServer(func(<-chan struct{}) error { return boom })
		sibling := newFakeServer(func(stop <-chan struct{}) error { <-stop; return nil })

		if err := server.Serve(t.Context(), failing, sibling); !errors.Is(err, boom) {
			t.Fatalf("expected boom error, got %v", err)
		}
		if !sibling.stopped.Load() {
			t.Fatal("expected sibling server to receive GracefulStop on error")
		}

		earlyExit := newFakeServer(func(<-chan struct{}) error { return nil })
		sibling2 := newFakeServer(func(stop <-chan struct{}) error { <-stop; return nil })
		if err := server.Serve(t.Context(), earlyExit, sibling2); err != nil {
			t.Fatalf("unexpected error on clean early exit: %v", err)
		}
		if !sibling2.stopped.Load() {
			t.Fatal("expected sibling server to receive GracefulStop on early nil exit")
		}
	})
}
