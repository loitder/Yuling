package memory

import (
	"context"
	"errors"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/internal/ylmaster/store"
)

const defaultNodeLeaseTTL = 15 * time.Second

var _ store.NodeStore = (*nodeStore)(nil)

type nodeStore struct {
	mu       sync.RWMutex
	leaseTTL time.Duration
	nodes    map[string]model.NodeRecord
}

func newNodeStore(leaseTTL time.Duration) *nodeStore {
	if leaseTTL <= 0 {
		leaseTTL = defaultNodeLeaseTTL
	}
	return &nodeStore{
		leaseTTL: leaseTTL,
		nodes:    make(map[string]model.NodeRecord),
	}
}

// Register inserts or refreshes a compute node record and resets its lease timestamp.
func (r *nodeStore) Register(_ context.Context, record model.NodeRecord) error {
	id := strings.TrimSpace(record.NodeID)
	if id == "" {
		return errors.New("store: node_id must not be empty")
	}
	ep := strings.TrimSpace(record.AdvertiseEndpoint)
	if ep == "" {
		return errors.New("store: advertise_endpoint must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now().UTC()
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
func (r *nodeStore) Heartbeat(_ context.Context, update model.HeartbeatUpdate) (bool, error) {
	id := strings.TrimSpace(update.NodeID)
	if id == "" {
		return false, errors.New("store: node_id must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.nodes[id]
	if !ok {
		return false, nil
	}

	now := time.Now().UTC()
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

// Deregister removes a node from storage immediately.
func (r *nodeStore) Deregister(_ context.Context, nodeID string) error {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return errors.New("store: node_id must not be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.nodes, id)
	return nil
}

// Get returns a snapshot of a single node with its live lease-evaluated State.
func (r *nodeStore) Get(_ context.Context, nodeID string) (model.NodeRecord, bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	rec, ok := r.nodes[strings.TrimSpace(nodeID)]
	if !ok {
		return model.NodeRecord{}, false, nil
	}
	return evaluateRecord(rec, time.Now().UTC(), r.leaseTTL), true, nil
}

// List returns all registered nodes sorted deterministically by NodeID.
func (r *nodeStore) List(_ context.Context) ([]model.NodeRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	now := time.Now().UTC()
	out := make([]model.NodeRecord, 0, len(r.nodes))
	for _, rec := range r.nodes {
		out = append(out, evaluateRecord(rec, now, r.leaseTTL))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].NodeID < out[j].NodeID
	})
	return out, nil
}

func evaluateRecord(rec model.NodeRecord, now time.Time, leaseTTL time.Duration) model.NodeRecord {
	out := cloneRecord(rec)
	out.State = computeState(out, now, leaseTTL)
	if out.State == model.NodeStateDown {
		out.Healthy = false
	}
	return out
}

func computeState(rec model.NodeRecord, now time.Time, leaseTTL time.Duration) model.NodeState {
	if rec.LastHeartbeatAt.IsZero() || now.Sub(rec.LastHeartbeatAt) > leaseTTL {
		return model.NodeStateDown
	}
	if !rec.Healthy {
		return model.NodeStateNotReady
	}
	return model.NodeStateReady
}

func cloneRecord(rec model.NodeRecord) model.NodeRecord {
	out := rec
	if rec.Labels != nil {
		out.Labels = maps.Clone(rec.Labels)
	}
	return out
}
