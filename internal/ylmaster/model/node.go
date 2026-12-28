// Package model defines domain entities shared across the yl-master store,
// biz, and handler layers without coupling to any storage driver or transport.
package model

import "time"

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
