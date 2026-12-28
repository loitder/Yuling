package http

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/pkg/errorsx"
	"github.com/loitder/yuling/pkg/httpx"
)

// ListNodes handles GET /v1/nodes.
func (h *Handler) ListNodes(c *gin.Context) {
	records, err := h.biz.Nodes().List(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, errorsx.New(http.StatusInternalServerError, "list_nodes_failed", "%v", err).WithCause(err))
		return
	}

	nodes := make([]NodeStatus, 0, len(records))
	for _, rec := range records {
		nodes = append(nodes, toNodeStatus(rec))
	}
	httpx.WriteResponse(c, NodeListResponse{Nodes: nodes}, nil)
}

// RunNodeDoctor handles GET /v1/nodes/:node_id/doctor.
func (h *Handler) RunNodeDoctor(c *gin.Context) {
	report, err := h.biz.Nodes().RunDoctor(c.Request.Context(), c.Param("node_id"))
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	payload, err := (protojson.MarshalOptions{
		UseProtoNames:   true,
		EmitUnpopulated: true,
	}).Marshal(report)
	if err != nil {
		httpx.WriteError(c, errorsx.New(http.StatusInternalServerError, "encode_failed", "encode doctor report failed").WithCause(err))
		return
	}

	code := http.StatusOK
	if !nodeclient.IsDoctorHealthy(report) {
		code = http.StatusServiceUnavailable
	}
	c.Data(code, "application/json; charset=utf-8", payload)
}

func toNodeStatus(rec model.NodeRecord) NodeStatus {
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
