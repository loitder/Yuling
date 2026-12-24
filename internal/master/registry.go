package master

import (
	"context"
	"errors"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"
)

// NodeState represents the lifecycle scheduling state of a registered compute node.
type NodeState string

const (
	// NodeStateReady means the node has a valid lease and passed readiness checks.
	NodeStateReady NodeState = "ready"
	// NodeStateNotReady means the node is heartbeating but reports unhealthy host/runtime probes.
	NodeStateNotReady NodeState = "not_ready"
	// NodeStateDown means the node's heartbeat lease has expired.
	NodeStateDown NodeState = "down"
)

// Default cluster lease timing constants.
const (
	DefaultHeartbeatInterval = 5 * time.Second
	DefaultNodeLeaseTTL      = 15 * time.Second
)

// ErrNodeNotFound is returned when a requested node ID does not exist in the registry.
var ErrNodeNotFound = errors.New("master: node not found")

// NodeRecord is the control-plane domain view of a compute node in the cluster.
type NodeRecord struct {
	NodeID            string
	AdvertiseEndpoint string
	NodeVersion       string
	OS                string
	Arch              string
	DataDir           string
	Labels            map[string]string
	MaxSandboxes      uint32
	ActiveSandboxes   uint32
	Healthy           bool
	State             NodeState
	RegisteredAt      time.Time
	LastHeartbeatAt   time.Time
}

// HeartbeatUpdate carries live telemetry delivered by a ylet node heartbeat.
type HeartbeatUpdate struct {
	NodeID            string
	Healthy           bool
	ActiveSandboxes   uint32
	AdvertiseEndpoint string
}

// NodeRegistry persists and queries compute node registrations and leases.
// M0.5–M3 uses MemoryNodeRegistry; M4 swaps in a Redis-backed implementation
// without modifying master scheduling or apiserver code.
type NodeRegistry interface {
	Register(ctx context.Context, record NodeRecord) error
	Heartbeat(ctx context.Context, update HeartbeatUpdate) (found bool, err error)
	Deregister(ctx context.Context, nodeID string) error
	Get(ctx context.Context, nodeID string) (NodeRecord, bool, error)
	List(ctx context.Context) ([]NodeRecord, error)
}

// MemoryNodeRegistry is a concurrency-safe in-memory NodeRegistry with lease TTL evaluation.
type MemoryNodeRegistry struct {
	mu       sync.RWMutex
	leaseTTL time.Duration
	now      func() time.Time
	nodes    map[string]NodeRecord
}

// NewMemoryNodeRegistry constructs an in-memory NodeRegistry with the given lease TTL.
func NewMemoryNodeRegistry(leaseTTL time.Duration) *MemoryNodeRegistry {
	if leaseTTL <= 0 {
		leaseTTL = DefaultNodeLeaseTTL
	}
	return &MemoryNodeRegistry{
		leaseTTL: leaseTTL,
		now:      time.Now,
		nodes:    make(map[string]NodeRecord),
	}
}

// SetClock overrides the clock used for lease expiration checks (intended for tests).
func (r *MemoryNodeRegistry) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = fn
}

// Register inserts or refreshes a compute node record and resets its lease timestamp.
func (r *MemoryNodeRegistry) Register(_ context.Context, record NodeRecord) error {
	id := strings.TrimSpace(record.NodeID)
	if id == "" {
		return errors.New("master: node_id must not be empty")
	}
	ep := strings.TrimSpace(record.AdvertiseEndpoint)
	if ep == "" {
		return errors.New("master: advertise_endpoint must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now().UTC()
	stored := cloneRecord(record)
	stored.NodeID = id
	stored.AdvertiseEndpoint = ep
	if existing, ok := r.nodes[id]; ok && !existing.RegisteredAt.IsZero() {
		stored.RegisteredAt = existing.RegisteredAt
	} else {
		stored.RegisteredAt = now
	}
	stored.LastHeartbeatAt = now
	stored.State = computeState(stored, now, r.leaseTTL)
	r.nodes[id] = stored
	return nil
}

// Heartbeat updates a node's lease timestamp, health, load, and optional advertise endpoint.
func (r *MemoryNodeRegistry) Heartbeat(_ context.Context, update HeartbeatUpdate) (bool, error) {
	id := strings.TrimSpace(update.NodeID)
	if id == "" {
		return false, errors.New("master: node_id must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.nodes[id]
	if !ok {
		return false, nil
	}

	now := r.now().UTC()
	rec.Healthy = update.Healthy
	rec.ActiveSandboxes = update.ActiveSandboxes
	if ep := strings.TrimSpace(update.AdvertiseEndpoint); ep != "" {
		rec.AdvertiseEndpoint = ep
	}
	rec.LastHeartbeatAt = now
	rec.State = computeState(rec, now, r.leaseTTL)
	r.nodes[id] = rec
	return true, nil
}

// Deregister removes a node from the registry immediately.
func (r *MemoryNodeRegistry) Deregister(_ context.Context, nodeID string) error {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return errors.New("master: node_id must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.nodes, id)
	return nil
}

// Get returns a snapshot of a single node with its live lease-evaluated State.
func (r *MemoryNodeRegistry) Get(_ context.Context, nodeID string) (NodeRecord, bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	rec, ok := r.nodes[strings.TrimSpace(nodeID)]
	if !ok {
		return NodeRecord{}, false, nil
	}
	return evaluateRecord(rec, r.now().UTC(), r.leaseTTL), true, nil
}

// List returns all registered nodes sorted deterministically by NodeID.
func (r *MemoryNodeRegistry) List(_ context.Context) ([]NodeRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	now := r.now().UTC()
	out := make([]NodeRecord, 0, len(r.nodes))
	for _, rec := range r.nodes {
		out = append(out, evaluateRecord(rec, now, r.leaseTTL))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].NodeID < out[j].NodeID
	})
	return out, nil
}

func evaluateRecord(rec NodeRecord, now time.Time, leaseTTL time.Duration) NodeRecord {
	out := cloneRecord(rec)
	out.State = computeState(out, now, leaseTTL)
	if out.State == NodeStateDown {
		out.Healthy = false
	}
	return out
}

func computeState(rec NodeRecord, now time.Time, leaseTTL time.Duration) NodeState {
	if rec.LastHeartbeatAt.IsZero() || now.Sub(rec.LastHeartbeatAt) > leaseTTL {
		return NodeStateDown
	}
	if !rec.Healthy {
		return NodeStateNotReady
	}
	return NodeStateReady
}

func cloneRecord(rec NodeRecord) NodeRecord {
	out := rec
	if rec.Labels != nil {
		out.Labels = maps.Clone(rec.Labels)
	}
	return out
}
