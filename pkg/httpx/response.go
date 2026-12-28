package httpx

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/pkg/errorsx"
)

// WriteResponse renders err via errorsx.FromError when err != nil, or writes
// data as a 200 OK JSON response otherwise.
func WriteResponse(c *gin.Context, data any, err error) {
	if err != nil {
		WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, data)
}

// WriteStatusResponse writes data with an explicit HTTP status code.
func WriteStatusResponse(c *gin.Context, status int, data any) {
	c.JSON(status, data)
}

// WriteError normalizes err into an *errorsx.ErrorX, logs 5xx root causes via
// slog, and serializes the structured JSON error body.
func WriteError(c *gin.Context, err error) {
	ex := errorsx.FromError(err)
	if ex.Code >= http.StatusInternalServerError {
		slog.Error(
			"http request error",
			"request_id", RequestIDFromGin(c),
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", ex.Code,
			"reason", ex.Reason,
			"err", err,
		)
	}
	c.JSON(ex.Code, ex)
}

// BindJSON decodes and validates a JSON request body (bounded by
// DefaultMaxBodyBytes) into T, returning an errorsx 400 InvalidArgument on error.
func BindJSON[T any](c *gin.Context) (T, error) {
	var req T
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, DefaultMaxBodyBytes)
	if err := c.ShouldBindJSON(&req); err != nil {
		return req, errorsx.ErrInvalidArgument.WithMessage("%v", err).WithCause(err)
	}
	return req, nil
}
