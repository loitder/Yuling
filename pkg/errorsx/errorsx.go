// Package errorsx defines a unified structured error model that carries an HTTP
// status code, stable machine-readable reason, human-readable message, and
// underlying cause, with automatic bidirectional HTTP <-> gRPC status mapping
// (preserving Reason across gRPC hops via google.rpc.ErrorInfo).
package errorsx

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Common immutable sentinel errors. Call WithMessage or WithCause to derive
// contextualized instances without mutating the sentinels.
var (
	ErrInvalidArgument   = New(http.StatusBadRequest, "invalid_argument", "invalid argument")
	ErrUnauthenticated   = New(http.StatusUnauthorized, "unauthenticated", "authentication required")
	ErrPermissionDenied  = New(http.StatusForbidden, "permission_denied", "permission denied")
	ErrNotFound          = New(http.StatusNotFound, "not_found", "resource not found")
	ErrAlreadyExists     = New(http.StatusConflict, "already_exists", "resource already exists")
	ErrResourceExhausted = New(http.StatusTooManyRequests, "resource_exhausted", "resource quota exhausted")
	ErrInternal          = New(http.StatusInternalServerError, "internal_error", "internal server error")
	ErrNotImplemented    = New(http.StatusNotImplemented, "not_implemented", "not implemented")
	ErrBadGateway        = New(http.StatusBadGateway, "bad_gateway", "upstream service error")
	ErrUnavailable       = New(http.StatusServiceUnavailable, "service_unavailable", "service unavailable")
	ErrDeadlineExceeded  = New(http.StatusGatewayTimeout, "deadline_exceeded", "request deadline exceeded")
	ErrCanceled          = New(499, "request_canceled", "request canceled")
)

// ErrorX represents a structured error shared across store, biz, HTTP, and gRPC layers.
type ErrorX struct {
	Code    int    `json:"-"`
	Reason  string `json:"error"`
	Message string `json:"message"`
	cause   error
}

// New constructs an ErrorX with HTTP status code, stable reason, and formatted message.
func New(code int, reason, format string, args ...any) *ErrorX {
	return &ErrorX{
		Code:    code,
		Reason:  reason,
		Message: fmt.Sprintf(format, args...),
	}
}

// Error implements the error interface.
func (e *ErrorX) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Reason, e.Message)
	}
	return e.Reason
}

// Unwrap returns the underlying cause for errors.Is / errors.As traversal.
func (e *ErrorX) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Cause returns the underlying cause error, if any.
func (e *ErrorX) Cause() error {
	return e.Unwrap()
}

// Is matches target when target is an *ErrorX with the same Reason (or same
// HTTP Code when both Reasons are empty).
func (e *ErrorX) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}
	t, ok := target.(*ErrorX)
	if !ok {
		return false
	}
	if e.Reason != "" || t.Reason != "" {
		return e.Reason == t.Reason
	}
	return e.Code == t.Code
}

// WithMessage returns a shallow copy of e with a formatted Message.
func (e *ErrorX) WithMessage(format string, args ...any) *ErrorX {
	cp := *e
	cp.Message = fmt.Sprintf(format, args...)
	return &cp
}

// WithCause returns a shallow copy of e wrapping cause.
func (e *ErrorX) WithCause(cause error) *ErrorX {
	cp := *e
	cp.cause = cause
	return &cp
}

// GRPCStatus converts e into a gRPC *status.Status with google.rpc.ErrorInfo
// details attached so Reason survives cross-process gRPC hops.
func (e *ErrorX) GRPCStatus() *status.Status {
	if e == nil {
		return status.New(codes.OK, "")
	}
	msg := e.Message
	if msg == "" {
		msg = e.Reason
	}
	st := status.New(httpToGRPCCode(e.Code), msg)
	if e.Reason != "" {
		if detailed, err := st.WithDetails(&errdetails.ErrorInfo{Reason: e.Reason}); err == nil {
			return detailed
		}
	}
	return st
}

// FromError normalizes any Go error into an *ErrorX.
//   - nil returns nil.
//   - *ErrorX (direct or wrapped) is extracted and defaulted safely.
//   - context.DeadlineExceeded / context.Canceled map to 504 / 499.
//   - gRPC status errors map to their HTTP status and recover ErrorInfo.Reason if present.
//   - Unknown errors map to 500 internal_error without leaking raw error text.
func FromError(err error) *ErrorX {
	if err == nil {
		return nil
	}

	var ex *ErrorX
	if errors.As(err, &ex) {
		cp := *ex
		if cp.Code == 0 {
			cp.Code = http.StatusInternalServerError
		}
		if cp.Reason == "" {
			cp.Reason = ErrInternal.Reason
		}
		if cp.Message == "" {
			cp.Message = http.StatusText(cp.Code)
		}
		return &cp
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return ErrDeadlineExceeded.WithCause(err)
	}
	if errors.Is(err, context.Canceled) {
		return ErrCanceled.WithCause(err)
	}

	if st, ok := status.FromError(err); ok {
		httpCode, reason := grpcToHTTPCode(st.Code())
		for _, detail := range st.Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() != "" {
				reason = info.GetReason()
				break
			}
		}
		msg := st.Message()
		if httpCode >= http.StatusInternalServerError && msg == "" {
			msg = ErrInternal.Message
		}
		return &ErrorX{
			Code:    httpCode,
			Reason:  reason,
			Message: msg,
			cause:   err,
		}
	}

	return ErrInternal.WithCause(err)
}

func httpToGRPCCode(httpCode int) codes.Code {
	switch httpCode {
	case http.StatusOK:
		return codes.OK
	case http.StatusBadRequest:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.NotFound
	case http.StatusConflict:
		return codes.AlreadyExists
	case http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case 499:
		return codes.Canceled
	case http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return codes.Unavailable
	case http.StatusGatewayTimeout:
		return codes.DeadlineExceeded
	default:
		if httpCode >= 400 && httpCode < 500 {
			return codes.InvalidArgument
		}
		return codes.Internal
	}
}

func grpcToHTTPCode(code codes.Code) (int, string) {
	switch code {
	case codes.OK:
		return http.StatusOK, ""
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		return http.StatusBadRequest, ErrInvalidArgument.Reason
	case codes.Unauthenticated:
		return http.StatusUnauthorized, ErrUnauthenticated.Reason
	case codes.PermissionDenied:
		return http.StatusForbidden, ErrPermissionDenied.Reason
	case codes.NotFound:
		return http.StatusNotFound, ErrNotFound.Reason
	case codes.AlreadyExists, codes.Aborted:
		return http.StatusConflict, ErrAlreadyExists.Reason
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests, ErrResourceExhausted.Reason
	case codes.Canceled:
		return 499, ErrCanceled.Reason
	case codes.Unimplemented:
		return http.StatusNotImplemented, ErrNotImplemented.Reason
	case codes.Unavailable:
		return http.StatusServiceUnavailable, ErrUnavailable.Reason
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout, ErrDeadlineExceeded.Reason
	default:
		return http.StatusInternalServerError, ErrInternal.Reason
	}
}
