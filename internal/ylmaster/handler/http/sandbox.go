package http

import (
	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/pkg/errorsx"
	"github.com/loitder/yuling/pkg/httpx"
)

// M1Placeholder returns 501 Not Implemented for routes scheduled in milestone M1.
func (h *Handler) M1Placeholder(c *gin.Context) {
	httpx.WriteError(c, errorsx.ErrNotImplemented.WithMessage("%s %s is scheduled for milestone M1", c.Request.Method, c.Request.URL.Path))
}
