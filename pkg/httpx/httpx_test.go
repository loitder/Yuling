package httpx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/loitder/yuling/pkg/httpx"
)

func TestEnginePanicRecoveryAndErrorRedaction(t *testing.T) {
	r := httpx.NewEngine()
	r.GET("/panic", func(*gin.Context) { panic("boom") })
	r.GET("/raw-err", func(c *gin.Context) {
		httpx.WriteResponse(c, nil, errors.New("sensitive internal detail"))
	})

	// 1. Panic is isolated and rendered as structured 500 JSON.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))
	var errBody struct {
		Error string `json:"error"`
	}
	if rec.Code != http.StatusInternalServerError || json.Unmarshal(rec.Body.Bytes(), &errBody) != nil || errBody.Error != "internal_error" {
		t.Fatalf("unexpected panic response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Unclassified errors never leak internal text in HTTP responses.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw-err", nil))
	if rec.Code != http.StatusInternalServerError || bytes.Contains(rec.Body.Bytes(), []byte("sensitive")) {
		t.Fatalf("raw error response unsafe: code=%d body=%s", rec.Code, rec.Body.String())
	}
}
