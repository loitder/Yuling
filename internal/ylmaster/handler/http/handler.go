// Package http implements the northbound HTTP gateway handler for yl-master
// (E2B-compatible REST, Streamable MCP, and cluster health/node views) using
// Gin and pkg/httpx, decoupled from business logic and storage via biz.IBiz.
package http

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/internal/ylmaster/biz"
	"github.com/loitder/yuling/pkg/httpx"
)

// Handler serves northbound HTTP/REST and MCP routes backed by biz.IBiz.
type Handler struct {
	biz    biz.IBiz
	engine *gin.Engine
}

var _ http.Handler = (*Handler)(nil)

// NewHandler constructs a northbound HTTP Handler backed by b.
func NewHandler(b biz.IBiz) (*Handler, error) {
	if b == nil {
		return nil, errors.New("http handler: biz must not be nil")
	}

	h := &Handler{
		biz:    b,
		engine: httpx.NewEngine(),
	}
	h.registerRoutes()
	return h, nil
}

// ServeHTTP satisfies http.Handler so Handler plugs directly into pkg/server.NewHTTPServer.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.engine.ServeHTTP(w, r)
}

func (h *Handler) registerRoutes() {
	h.engine.GET("/healthz", h.Healthz)

	v1 := h.engine.Group("/v1")
	{
		v1.GET("/nodes", h.ListNodes)
		v1.GET("/nodes/:node_id/doctor", h.RunNodeDoctor)
	}

	// E2B-compatible sandbox lifecycle routes (wired in M1).
	sandboxes := h.engine.Group("/sandboxes")
	{
		sandboxes.GET("", h.M1Placeholder)
		sandboxes.POST("", h.M1Placeholder)
	}

	// Native Model Context Protocol (Streamable HTTP) endpoint (wired in M1 via gin.WrapH).
	h.engine.GET("/mcp", h.M1Placeholder)
	h.engine.POST("/mcp", h.M1Placeholder)
}
