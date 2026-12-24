// Package controlplane implements the northbound HTTP gateway and orchestrator
// for Yuling (E2B-compatible endpoints, Streamable MCP, and node health aggregation).
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/pkg/version"
)

// NodeBackend abstracts communication with a downstream Rust ylet compute node.
type NodeBackend interface {
	Endpoint() string
	Info(ctx context.Context) (*nodev1.NodeInfo, error)
	Doctor(ctx context.Context) (*nodev1.DoctorReport, error)
}

// NodeStatus is the northbound HTTP summary representation of a downstream ylet node.
type NodeStatus struct {
	NodeVersion     string `json:"node_version"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	DataDir         string `json:"data_dir"`
	Healthy         bool   `json:"healthy"`
	ActiveSandboxes uint32 `json:"active_sandboxes"`
}

// HealthStatus is returned by GET /healthz on the Go control plane.
type HealthStatus struct {
	ControlPlaneVersion string      `json:"control_plane_version"`
	Status              string      `json:"status"`
	NodeEndpoint        string      `json:"node_endpoint"`
	Node                *NodeStatus `json:"node,omitempty"`
	Error               string      `json:"error,omitempty"`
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

// Config configures a controlplane Server.
type Config struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	PrimaryNode       NodeBackend
}

// Server serves northbound HTTP routes backed by downstream ylet nodes.
type Server struct {
	cfg Config
	mux *http.ServeMux
}

// New constructs a Server from cfg, applying safe defaults for zero-valued timeouts.
func New(cfg Config) (*Server, error) {
	if cfg.PrimaryNode == nil {
		return nil, errors.New("controlplane: PrimaryNode must not be nil")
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
		log.Printf(
			"yl-master %s listening on http://%s (downstream node=%s)",
			version.Short(),
			s.cfg.Addr,
			s.cfg.PrimaryNode.Endpoint(),
		)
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
	s.mux.HandleFunc("GET /v1/nodes/primary/doctor", s.handleNodeDoctor)

	// E2B-compatible sandbox lifecycle routes (wired to ylet in M1).
	s.mux.HandleFunc("GET /sandboxes", s.handleM1Placeholder)
	s.mux.HandleFunc("POST /sandboxes", s.handleM1Placeholder)

	// Native Model Context Protocol (Streamable HTTP) endpoint (wired in M1).
	s.mux.HandleFunc("POST /mcp", s.handleM1Placeholder)
	s.mux.HandleFunc("GET /mcp", s.handleM1Placeholder)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	info, err := s.cfg.PrimaryNode.Info(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, HealthStatus{
			ControlPlaneVersion: version.Short(),
			Status:              "degraded",
			NodeEndpoint:        s.cfg.PrimaryNode.Endpoint(),
			Error:               err.Error(),
		})
		return
	}

	status := "ok"
	code := http.StatusOK
	if !info.GetHealthy() {
		status = "unhealthy_node"
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, HealthStatus{
		ControlPlaneVersion: version.Short(),
		Status:              status,
		NodeEndpoint:        s.cfg.PrimaryNode.Endpoint(),
		Node: &NodeStatus{
			NodeVersion:     info.GetNodeVersion(),
			OS:              info.GetOs(),
			Arch:            info.GetArch(),
			DataDir:         info.GetDataDir(),
			Healthy:         info.GetHealthy(),
			ActiveSandboxes: info.GetActiveSandboxes(),
		},
	})
}

func (s *Server) handleNodeDoctor(w http.ResponseWriter, r *http.Request) {
	report, err := s.cfg.PrimaryNode.Doctor(r.Context())
	if err != nil {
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
