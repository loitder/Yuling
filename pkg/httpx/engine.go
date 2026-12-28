// Package httpx provides a thin Gin engine wrapper, standard slog-backed
// middlewares (RequestID, Logger, Recovery), and unified JSON response/binding
// helpers aligned with pkg/errorsx for control-plane HTTP APIs.
//
// High-throughput data-plane proxies (yl-proxy, yl-egress) should use net/http
// directly instead of Gin.
package httpx

import (
	"sync"

	"github.com/gin-gonic/gin"
)

// DefaultMaxBodyBytes bounds JSON request body decoding to prevent OOM abuse.
const DefaultMaxBodyBytes int64 = 4 << 20 // 4 MiB

var releaseModeOnce sync.Once

// NewEngine constructs a release-mode Gin engine with standard RequestID,
// structured slog Logger, and panic Recovery middlewares installed.
func NewEngine(extraMiddlewares ...gin.HandlerFunc) *gin.Engine {
	releaseModeOnce.Do(func() {
		gin.SetMode(gin.ReleaseMode)
	})

	r := gin.New()
	r.Use(RequestID(), Logger(), Recovery())
	if len(extraMiddlewares) > 0 {
		r.Use(extraMiddlewares...)
	}
	return r
}
