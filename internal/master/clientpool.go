package master

import (
	"context"
	"errors"
	"fmt"
	"sync"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
)

// NodeBackend abstracts a pooled southbound Node API v1 gRPC client to a single ylet node.
type NodeBackend interface {
	Endpoint() string
	Info(ctx context.Context) (*nodev1.NodeInfo, error)
	Doctor(ctx context.Context) (*nodev1.DoctorReport, error)
	Close() error
}

// NodeDialer creates a NodeBackend connected to endpoint.
type NodeDialer func(endpoint string) (NodeBackend, error)

// ClientPool lazily maintains and reuses NodeBackend connections keyed by nodeID.
// When a node's advertise endpoint changes (e.g. IP drift after restart), the old
// connection is transparently replaced and closed.
type ClientPool struct {
	dialer NodeDialer

	mu      sync.Mutex
	closed  bool
	clients map[string]pooledClient
}

type pooledClient struct {
	endpoint string
	client   NodeBackend
}

// NewClientPool creates a ClientPool using dialer (defaults to nodeclient.New).
func NewClientPool(dialer NodeDialer) *ClientPool {
	if dialer == nil {
		dialer = func(endpoint string) (NodeBackend, error) {
			return nodeclient.New(endpoint)
		}
	}
	return &ClientPool{
		dialer:  dialer,
		clients: make(map[string]pooledClient),
	}
}

// Get returns a pooled NodeBackend for nodeID at endpoint, dialing lazily or
// replacing the cached client if endpoint changed.
func (p *ClientPool) Get(nodeID, endpoint string) (NodeBackend, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil, errors.New("master: node client pool is closed")
	}

	if existing, ok := p.clients[nodeID]; ok {
		if existing.endpoint == endpoint {
			return existing.client, nil
		}
		_ = existing.client.Close()
		delete(p.clients, nodeID)
	}

	client, err := p.dialer(endpoint)
	if err != nil {
		return nil, fmt.Errorf("dial node %q (%s): %w", nodeID, endpoint, err)
	}
	p.clients[nodeID] = pooledClient{
		endpoint: endpoint,
		client:   client,
	}
	return client, nil
}

// Evict closes and removes any cached client for nodeID.
func (p *ClientPool) Evict(nodeID string) {
	p.mu.Lock()
	existing, ok := p.clients[nodeID]
	if ok {
		delete(p.clients, nodeID)
	}
	p.mu.Unlock()

	if ok {
		_ = existing.client.Close()
	}
}

// Close closes every pooled client and prevents new dials.
func (p *ClientPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	snapshot := p.clients
	p.clients = make(map[string]pooledClient)
	p.mu.Unlock()

	var errs []error
	for _, entry := range snapshot {
		if err := entry.client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
