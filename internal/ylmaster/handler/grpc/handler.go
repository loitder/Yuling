// Package grpc implements the ClusterService gRPC transport handler for
// yl-master, delegating business logic to biz.IBiz.
package grpc

import (
	"errors"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/ylmaster/biz"
)

// Handler implements yuling.master.v1.ClusterServiceServer for ylet compute nodes.
type Handler struct {
	masterv1.UnimplementedClusterServiceServer
	biz biz.IBiz
}

var _ masterv1.ClusterServiceServer = (*Handler)(nil)

// NewHandler constructs a ClusterService gRPC Handler backed by b.
func NewHandler(b biz.IBiz) (*Handler, error) {
	if b == nil {
		return nil, errors.New("grpc handler: biz must not be nil")
	}
	return &Handler{biz: b}, nil
}
