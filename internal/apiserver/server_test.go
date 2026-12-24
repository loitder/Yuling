package apiserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/apiserver"
	"github.com/loitder/yuling/internal/master"
)

type fakeMaster struct {
	nodes  []master.NodeRecord
	report *nodev1.DoctorReport
	err    error
}

func (f *fakeMaster) ListNodes(_ context.Context) ([]master.NodeRecord, error) {
	return f.nodes, f.err
}

func (f *fakeMaster) GetNode(_ context.Context, nodeID string) (master.NodeRecord, bool, error) {
	for _, n := range f.nodes {
		if n.NodeID == nodeID {
			return n, true, nil
		}
	}
	return master.NodeRecord{}, false, nil
}

func (f *fakeMaster) RunNodeDoctor(_ context.Context, nodeID string) (*nodev1.DoctorReport, error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, n := range f.nodes {
		if n.NodeID == nodeID {
			return f.report, nil
		}
	}
	return nil, master.ErrNodeNotFound
}

func newTestServer(t *testing.T, svc apiserver.MasterService) *apiserver.Server {
	t.Helper()
	srv, err := apiserver.New(apiserver.Config{Master: svc})
	if err != nil {
		t.Fatalf("build apiserver: %v", err)
	}
	return srv
}

func TestHealthzAndListNodes(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{
		nodes: []master.NodeRecord{
			{
				NodeID:            "node-1",
				AdvertiseEndpoint: "grpc://10.0.1.11:9090",
				NodeVersion:       "0.1.0",
				OS:                "linux",
				Arch:              "aarch64",
				DataDir:           "/var/lib/yuling",
				State:             master.NodeStateReady,
				Healthy:           true,
				LastHeartbeatAt:   time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC),
			},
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
	if got.Status != "ok" || got.NodesReady != 1 || len(got.Nodes) != 1 || got.Nodes[0].NodeID != "node-1" {
		t.Fatalf("unexpected HealthStatus: %+v", got)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /v1/nodes, got %d", rec.Code)
	}
	var list apiserver.NodeListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode NodeListResponse: %v", err)
	}
	if len(list.Nodes) != 1 || list.Nodes[0].AdvertiseEndpoint != "grpc://10.0.1.11:9090" {
		t.Fatalf("unexpected NodeListResponse: %+v", list)
	}
}

func TestHealthzReportsDegradedWhenNoNodesRegistered(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable, got %d", rec.Code)
	}
}

func TestNodeDoctorLookupAndM1Placeholder(t *testing.T) {
	srv := newTestServer(t, &fakeMaster{
		nodes: []master.NodeRecord{{NodeID: "node-1", State: master.NodeStateReady, Healthy: true}},
		report: &nodev1.DoctorReport{
			Os:      "linux",
			Arch:    "aarch64",
			DataDir: "/var/lib/yuling",
			Checks: []*nodev1.CheckItem{
				{Name: "kvm", Status: nodev1.CheckStatus_CHECK_STATUS_PASS, Detail: "ok"},
			},
		},
	})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/nodes/node-1/doctor", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for node-1 doctor, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/nodes/unknown/doctor", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for unknown node doctor, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sandboxes", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 Not Implemented for M1 placeholder, got %d", rec.Code)
	}
}
