package grpcx_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/pkg/errorsx"
	"github.com/loitder/yuling/pkg/grpcx"
)

type testClusterServer struct {
	masterv1.UnimplementedClusterServiceServer
}

func (s *testClusterServer) RegisterNode(_ context.Context, req *masterv1.RegisterNodeRequest) (*masterv1.RegisterNodeResponse, error) {
	switch req.GetNode().GetNodeId() {
	case "panic":
		panic("boom in rpc")
	case "not-found":
		return nil, errorsx.New(http.StatusNotFound, "node_not_found", "node missing")
	case "raw-err":
		return nil, errors.New("internal db secret")
	default:
		return &masterv1.RegisterNodeResponse{HeartbeatIntervalSeconds: 5}, nil
	}
}

func TestDefaultServerOptionsRecoveryAndErrorMapping(t *testing.T) {
	lis := bufconn.Listen(1024 * 1024)
	t.Cleanup(func() { _ = lis.Close() })

	srv := grpc.NewServer(grpcx.DefaultServerOptions()...)
	masterv1.RegisterClusterServiceServer(srv, &testClusterServer{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	client := masterv1.NewClusterServiceClient(conn)
	ctx := t.Context()

	// 1. Panic is recovered and translated to codes.Internal.
	_, err = client.RegisterNode(ctx, &masterv1.RegisterNodeRequest{
		Node: &masterv1.NodeRegistration{NodeId: "panic"},
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("panic RPC code=%v, want Internal (err=%v)", status.Code(err), err)
	}

	// 2. *errorsx.ErrorX preserves exact gRPC code and ErrorInfo Reason over the wire.
	_, err = client.RegisterNode(ctx, &masterv1.RegisterNodeRequest{
		Node: &masterv1.NodeRegistration{NodeId: "not-found"},
	})
	got := errorsx.FromError(err)
	if status.Code(err) != codes.NotFound || got.Reason != "node_not_found" || got.Message != "node missing" {
		t.Fatalf("not-found RPC round-trip mismatch: code=%v parsed=%+v", status.Code(err), got)
	}

	// 3. Plain non-status error becomes Internal without leaking raw secret text.
	_, err = client.RegisterNode(ctx, &masterv1.RegisterNodeRequest{
		Node: &masterv1.NodeRegistration{NodeId: "raw-err"},
	})
	if status.Code(err) != codes.Internal || strings.Contains(err.Error(), "secret") {
		t.Fatalf("raw-err leaked or wrong code: %v", err)
	}
}
