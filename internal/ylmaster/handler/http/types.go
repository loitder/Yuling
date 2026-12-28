package http

// NodeStatus is the northbound HTTP summary representation of a registered ylet node.
type NodeStatus struct {
	NodeID            string `json:"node_id"`
	AdvertiseEndpoint string `json:"advertise_endpoint"`
	NodeVersion       string `json:"node_version"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	DataDir           string `json:"data_dir"`
	State             string `json:"state"`
	Healthy           bool   `json:"healthy"`
	ActiveSandboxes   uint32 `json:"active_sandboxes"`
	LastHeartbeatAt   string `json:"last_heartbeat_at,omitempty"`
}

// NodeListResponse is returned by GET /v1/nodes.
type NodeListResponse struct {
	Nodes []NodeStatus `json:"nodes"`
}

// HealthStatus is returned by GET /healthz on the northbound API server.
type HealthStatus struct {
	ControlPlaneVersion string       `json:"control_plane_version"`
	Status              string       `json:"status"`
	NodesTotal          int          `json:"nodes_total"`
	NodesReady          int          `json:"nodes_ready"`
	Nodes               []NodeStatus `json:"nodes"`
	Error               string       `json:"error,omitempty"`
}
