package apiserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/apiserver"
)

type fakeMaster struct {
	info   *nodev1.NodeInfo
	report *nodev1.DoctorReport
	err    error
}

func (f *fakeMaster) PrimaryNodeEndpoint() string { return "unix:///test/ylet.sock" }
func (f *fakeMaster) GetPrimaryNodeInfo(_ context.Context) (*nodev1.NodeInfo, error) {
	return f.info, f.err
}
func (f *fakeMaster) RunPrimaryNodeDoctor(_ context.Context) (*nodev1.DoctorReport, error) {
	return f.report, f.err
}

func newTestServer(t *testing.T, svc apiserver.MasterService) *apiserver.Server {
	t.Helper()
	srv, err := apiserver.New(apiserver.Config{Master: svc})
	if err != nil {
		t.Fatalf("build apiserver: %v", err)
	}
	return srv
}

func TestHealthzReflectsDownstreamNode(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{
		info: &nodev1.NodeInfo{
			NodeVersion: "0.1.0",
			Os:          "linux",
			Arch:        "aarch64",
			DataDir:     "/var/lib/yuling",
			Healthy:     true,
		},
	})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	var got apiserver.HealthStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode HealthStatus: %v", err)
	}
	if got.Status != "ok" || got.Node == nil || got.Node.Arch != "aarch64" {
		t.Fatalf("unexpected HealthStatus: %+v", got)
	}
}

func TestHealthzReportsDegradedWhenNodeUnreachable(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{err: errors.New("socket missing")})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable, got %d", rec.Code)
	}
}

func TestNodeDoctorAndM1Placeholder(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{
		report: &nodev1.DoctorReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: "/var/lib/yuling",
			Checks: []*nodev1.CheckItem{
				{
					Name:   "kvm",
					Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
					Detail: "ok",
				},
			},
		},
	})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/nodes/primary/doctor", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for doctor, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sandboxes", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 Not Implemented for M1 placeholder, got %d", rec.Code)
	}
}
