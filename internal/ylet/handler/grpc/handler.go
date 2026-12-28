// Package grpc implements the Node API v1 gRPC transport handler for ylet,
// delegating business logic to biz.IBiz.
package grpc

import (
	"errors"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/ylet/biz"
)

// Handler implements yuling.node.v1.NodeServiceServer backed by biz.IBiz.
type Handler struct {
	nodev1.UnimplementedNodeServiceServer
	biz biz.IBiz
}

var _ nodev1.NodeServiceServer = (*Handler)(nil)

// NewHandler constructs a Node API v1 gRPC Handler backed by b.
func NewHandler(b biz.IBiz) (*Handler, error) {
	if b == nil {
		return nil, errors.New("grpc handler: biz must not be nil")
	}
	return &Handler{biz: b}, nil
}
