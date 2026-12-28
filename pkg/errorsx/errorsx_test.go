package errorsx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/loitder/yuling/pkg/errorsx"
)

func TestErrorXSentinelSafetyGRPCRoundTripAndRedaction(t *testing.T) {
	sentinel := errorsx.New(http.StatusNotFound, "node_not_found", "node not found")
	cause := errors.New("backing store miss")

	derived := sentinel.WithMessage("node %q not found", "n1").WithCause(cause)
	wrapped := fmt.Errorf("run doctor: %w", derived)

	// 1. Sentinel must stay immutable while wrapped derivatives match via errors.Is.
	if sentinel.Message != "node not found" || sentinel.Cause() != nil {
		t.Fatalf("sentinel was mutated: %+v", sentinel)
	}
	if !errors.Is(wrapped, sentinel) || !errors.Is(wrapped, cause) {
		t.Fatalf("expected wrapped error to match sentinel and cause")
	}

	// 2. gRPC status round-trip preserves exact business Reason via errdetails.ErrorInfo.
	st := errorsx.FromError(wrapped).GRPCStatus()
	if st.Code() != codes.NotFound {
		t.Fatalf("gRPC code=%v, want NotFound", st.Code())
	}
	recovered := errorsx.FromError(st.Err())
	if !errors.Is(recovered, sentinel) || recovered.Code != http.StatusNotFound || recovered.Reason != "node_not_found" {
		t.Fatalf("gRPC round-trip lost Reason/Code: %+v", recovered)
	}

	// 3. Unknown plain errors must be redacted externally while keeping cause unwrappable.
	plain := errors.New("secret db password leak")
	ex := errorsx.FromError(plain)
	if ex.Code != http.StatusInternalServerError || ex.Message != "internal server error" || !errors.Is(ex, plain) {
		t.Fatalf("unexpected plain error normalization: %+v", ex)
	}

	if got := errorsx.FromError(fmt.Errorf("call ylet: %w", context.DeadlineExceeded)); got.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 for DeadlineExceeded, got %+v", got)
	}
}
