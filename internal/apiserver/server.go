// Package apiserver implements the northbound HTTP gateway and protocol adapter
// for Yuling (E2B-compatible REST, Streamable MCP, and cluster health/node views),
// decoupled from the orchestration core via MasterService.
package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/master"
	"github.com/loitder/yuling/pkg/version"
)

// MasterService defines the cluster orchestration operations consumed by the
// northbound HTTP API server. It can be satisfied by an in-process master.Service
// or a future remote gRPC client when cmd/yl-api is deployed independently.
type MasterService interface {
	ListNodes(ctx context.Context) ([]master.NodeRecord, error)
	GetNode(ctx context.Context, nodeID string) (master.NodeRecord, bool, error)
	RunNodeDoctor(ctx context.Context, nodeID string) (*nodev1.DoctorReport, error)
}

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

// APIError represents a structured northbound HTTP error response.
type APIError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// Default server configuration values applied when Config fields are zero-valued.
const (
	DefaultAddr              = "127.0.0.1:8080"
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultShutdownTimeout   = 5 * time.Second
)

// Config configures a northbound HTTP Server.
type Config struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	Master            MasterService
}

// Server serves northbound HTTP/REST and MCP routes backed by a MasterService.
type Server struct {
	cfg Config
	mux *http.ServeMux
}

// New constructs a Server from cfg, applying safe defaults for zero-valued timeouts.
func New(cfg Config) (*Server, error) {
	if cfg.Master == nil {
		return nil, errors.New("apiserver: Master must not be nil")
	}
	if cfg.Addr == "" {
		cfg.Addr = DefaultAddr
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = DefaultReadHeaderTimeout
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = DefaultShutdownTimeout
	}

	s := &Server{
		cfg: cfg,
		mux: http.NewServeMux(),
	}
	s.registerRoutes()
	return s, nil
}

// ServeHTTP satisfies http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Run starts listening on cfg.Addr and shuts down gracefully when ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	httpServer := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("yl-master %s northbound HTTP listening on http://%s", version.Short(), s.cfg.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /v1/nodes", s.handleListNodes)
	s.mux.HandleFunc("GET /v1/nodes/{node_id}/doctor", s.handleNodeDoctor)

	// E2B-compatible sandbox lifecycle routes (wired to master/ylet in M1).
	s.mux.HandleFunc("GET /sandboxes", s.handleM1Placeholder)
	s.mux.HandleFunc("POST /sandboxes", s.handleM1Placeholder)

	// Native Model Context Protocol (Streamable HTTP) endpoint (wired in M1).
	s.mux.HandleFunc("POST /mcp", s.handleM1Placeholder)
	s.mux.HandleFunc("GET /mcp", s.handleM1Placeholder)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	records, err := s.cfg.Master.ListNodes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, HealthStatus{
			ControlPlaneVersion: version.Short(),
			Status:              "degraded",
			Nodes:               []NodeStatus{},
			Error:               err.Error(),
		})
		return
	}

	nodes := make([]NodeStatus, 0, len(records))
	ready := 0
	for _, rec := range records {
		if rec.State == master.NodeStateReady {
			ready++
		}
		nodes = append(nodes, toNodeStatus(rec))
	}

	status := "ok"
	code := http.StatusOK
	errMsg := ""
	if ready == 0 {
		status = "degraded"
		code = http.StatusServiceUnavailable
		if len(nodes) == 0 {
			errMsg = "no compute nodes registered"
		} else {
			errMsg = "no ready compute nodes available"
		}
	}

	writeJSON(w, code, HealthStatus{
		ControlPlaneVersion: version.Short(),
		Status:              status,
		NodesTotal:          len(nodes),
		NodesReady:          ready,
		Nodes:               nodes,
		Error:               errMsg,
	})
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	records, err := s.cfg.Master.ListNodes(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_nodes_failed", err.Error())
		return
	}

	nodes := make([]NodeStatus, 0, len(records))
	for _, rec := range records {
		nodes = append(nodes, toNodeStatus(rec))
	}
	writeJSON(w, http.StatusOK, NodeListResponse{Nodes: nodes})
}

func (s *Server) handleNodeDoctor(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("node_id")
	report, err := s.cfg.Master.RunNodeDoctor(r.Context(), nodeID)
	if err != nil {
		if errors.Is(err, master.ErrNodeNotFound) {
			writeError(w, http.StatusNotFound, "node_not_found", err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "node_unreachable", err.Error())
		return
	}

	payload, err := (protojson.MarshalOptions{
		UseProtoNames:   true,
		EmitUnpopulated: true,
	}).Marshal(report)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encode_failed", err.Error())
		return
	}

	code := http.StatusOK
	if !isDoctorHealthy(report) {
		code = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(payload)
}

func (s *Server) handleM1Placeholder(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, "not_implemented", r.Method+" "+r.URL.Path+" is scheduled for milestone M1")
}

func toNodeStatus(rec master.NodeRecord) NodeStatus {
	ts := ""
	if !rec.LastHeartbeatAt.IsZero() {
		ts = rec.LastHeartbeatAt.UTC().Format(time.RFC3339)
	}
	return NodeStatus{
		NodeID:            rec.NodeID,
		AdvertiseEndpoint: rec.AdvertiseEndpoint,
		NodeVersion:       rec.NodeVersion,
		OS:                rec.OS,
		Arch:              rec.Arch,
		DataDir:           rec.DataDir,
		State:             string(rec.State),
		Healthy:           rec.Healthy,
		ActiveSandboxes:   rec.ActiveSandboxes,
		LastHeartbeatAt:   ts,
	}
}

func isDoctorHealthy(report *nodev1.DoctorReport) bool {
	if report == nil || len(report.GetChecks()) == 0 {
		return false
	}
	for _, c := range report.GetChecks() {
		if c.GetStatus() == nodev1.CheckStatus_CHECK_STATUS_FAIL ||
			c.GetStatus() == nodev1.CheckStatus_CHECK_STATUS_UNSPECIFIED {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, APIError{
		Error:   code,
		Message: message,
	})
}
