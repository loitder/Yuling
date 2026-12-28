package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/pkg/httpx"
	"github.com/loitder/yuling/pkg/version"
)

// Healthz handles GET /healthz.
func (h *Handler) Healthz(c *gin.Context) {
	records, err := h.biz.Nodes().List(c.Request.Context())
	if err != nil {
		httpx.WriteStatusResponse(c, http.StatusServiceUnavailable, HealthStatus{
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
		if rec.State == model.NodeStateReady {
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

	httpx.WriteStatusResponse(c, code, HealthStatus{
		ControlPlaneVersion: version.Short(),
		Status:              status,
		NodesTotal:          len(nodes),
		NodesReady:          ready,
		Nodes:               nodes,
		Error:               errMsg,
	})
}
