package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/pkg/errorsx"
)

// HeaderRequestID is the HTTP header carrying correlation request IDs.
const HeaderRequestID = "X-Request-ID"

type requestIDCtxKey struct{}

const (
	ginRequestIDKey = "yuling.request_id"
	maxRequestIDLen = 128
)

// RequestIDFromContext extracts the correlation request ID from ctx, if present.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDCtxKey{}).(string)
	return id
}

// RequestIDFromGin extracts the correlation request ID from a Gin context.
func RequestIDFromGin(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if v, ok := c.Get(ginRequestIDKey); ok {
		if id, ok := v.(string); ok {
			return id
		}
	}
	return RequestIDFromContext(c.Request.Context())
}

// RequestID propagates an incoming X-Request-ID header (or generates a new
// 128-bit hex ID) into both the response header and request context.
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := strings.TrimSpace(c.GetHeader(HeaderRequestID))
		if id == "" || len(id) > maxRequestIDLen {
			id = newRequestID()
		}
		c.Set(ginRequestIDKey, id)
		c.Header(HeaderRequestID, id)
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestIDCtxKey{}, id))
		c.Next()
	}
}

// Logger emits structured slog access logs for every HTTP request.
// Healthy GET /healthz probes are logged at Debug level to prevent log spam.
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		rawQuery := c.Request.URL.RawQuery

		c.Next()

		status := c.Writer.Status()
		latency := time.Since(start)
		if rawQuery != "" {
			path = path + "?" + rawQuery
		}

		attrs := []any{
			"request_id", RequestIDFromGin(c),
			"method", c.Request.Method,
			"path", path,
			"status", status,
			"latency", latency,
			"client_ip", c.ClientIP(),
		}

		switch {
		case status >= http.StatusInternalServerError:
			slog.Error("http request", attrs...)
		case status >= http.StatusBadRequest:
			slog.Warn("http request", attrs...)
		case c.Request.Method == http.MethodGet && c.Request.URL.Path == "/healthz" && status == http.StatusOK:
			slog.Debug("http request", attrs...)
		default:
			slog.Info("http request", attrs...)
		}
	}
}

// Recovery catches panics in HTTP handlers, logs the stack trace via slog, and
// responds with a structured 500 JSON error without crashing the daemon.
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error(
					"http handler panicked",
					"request_id", RequestIDFromGin(c),
					"method", c.Request.Method,
					"path", c.Request.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				if !c.Writer.Written() {
					c.AbortWithStatusJSON(errorsx.ErrInternal.Code, errorsx.ErrInternal)
					return
				}
				c.Abort()
			}
		}()
		c.Next()
	}
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-fallback"
	}
	return hex.EncodeToString(b[:])
}
