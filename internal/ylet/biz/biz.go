// Package biz aggregates the domain business logic services for ylet behind
// the IBiz interface, decoupling Node API v1 handlers from runtime drivers.
package biz

import (
	nodebiz "github.com/loitder/yuling/internal/ylet/biz/node"
	"github.com/loitder/yuling/internal/ylet/runtime"
)

// IBiz is the root business logic facade consumed by ylet handlers and workers.
type IBiz interface {
	Node() nodebiz.NodeBiz
}

// Biz implements IBiz over local runtime probers/drivers.
type Biz struct {
	node *nodebiz.Biz
}

var _ IBiz = (*Biz)(nil)

// NewBiz constructs the ylet business layer from local runtime probers.
func NewBiz(dataDir string, host runtime.HostProber, ctrd runtime.ContainerdProber, shim runtime.ShimProber) (*Biz, error) {
	n, err := nodebiz.New(dataDir, host, ctrd, shim)
	if err != nil {
		return nil, err
	}
	return &Biz{node: n}, nil
}

// Node returns the node readiness and identity business service.
func (b *Biz) Node() nodebiz.NodeBiz {
	return b.node
}
