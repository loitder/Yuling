// Package grpcx provides reusable gRPC server interceptor chains (Recovery,
// RequestID, structured slog Logger, and errorsx-to-status ErrorMapper)
// designed to plug directly into pkg/server.NewGRPCServer.
package grpcx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/loitder/yuling/pkg/errorsx"
)

// MetadataRequestIDKey is the gRPC metadata key carrying correlation request IDs.
const MetadataRequestIDKey = "x-request-id"

type requestIDCtxKey struct{}

const (
	healthMethodPrefix = "/grpc.health.v1.Health/"
	maxRequestIDLen    = 128
)

// RequestIDFromContext returns the correlation request ID injected by
// UnaryRequestID / StreamRequestID, if present.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDCtxKey{}).(string)
	return id
}

// DefaultServerOptions returns standard unary and stream interceptor chains:
// Recovery -> RequestID -> Logger -> ErrorMapper (outer to inner).
func DefaultServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(
			UnaryRecovery(),
			UnaryRequestID(),
			UnaryLogger(),
			UnaryErrorMapper(),
		),
		grpc.ChainStreamInterceptor(
			StreamRecovery(),
			StreamRequestID(),
			StreamLogger(),
			StreamErrorMapper(),
		),
	}
}

// UnaryRecovery catches panics in unary RPC handlers and returns codes.Internal.
func UnaryRecovery() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (_ any, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error(
					"gRPC unary handler panicked",
					"method", info.FullMethod,
					"request_id", RequestIDFromContext(ctx),
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				err = status.Error(codes.Internal, errorsx.ErrInternal.Message)
			}
		}()
		return handler(ctx, req)
	}
}

// StreamRecovery catches panics in streaming RPC handlers and returns codes.Internal.
func StreamRecovery() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error(
					"gRPC stream handler panicked",
					"method", info.FullMethod,
					"request_id", RequestIDFromContext(ss.Context()),
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				err = status.Error(codes.Internal, errorsx.ErrInternal.Message)
			}
		}()
		return handler(srv, ss)
	}
}

// UnaryRequestID extracts or generates x-request-id in ctx.
func UnaryRequestID() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return handler(withRequestID(ctx), req)
	}
}

// StreamRequestID extracts or generates x-request-id in the stream context.
func StreamRequestID() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		wrapped := &wrappedStream{
			ServerStream: ss,
			ctx:          withRequestID(ss.Context()),
		}
		return handler(srv, wrapped)
	}
}

// UnaryLogger emits structured slog access logs for unary RPC calls.
// Healthy gRPC health checks are logged at Debug level to avoid noise.
func UnaryLogger() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		logRPC(ctx, "unary", info.FullMethod, time.Since(start), err)
		return resp, err
	}
}

// StreamLogger emits structured slog access logs for streaming RPC calls.
func StreamLogger() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		err := handler(srv, ss)
		logRPC(ss.Context(), "stream", info.FullMethod, time.Since(start), err)
		return err
	}
}

// UnaryErrorMapper translates *errorsx.ErrorX and plain errors into canonical
// gRPC status errors while logging internal causes.
func UnaryErrorMapper() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			return resp, mapError(ctx, info.FullMethod, err)
		}
		return resp, nil
	}
}

// StreamErrorMapper translates *errorsx.ErrorX and plain errors for stream RPCs.
func StreamErrorMapper() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := handler(srv, ss); err != nil {
			return mapError(ss.Context(), info.FullMethod, err)
		}
		return nil
	}
}

func mapError(ctx context.Context, method string, err error) error {
	var ex *errorsx.ErrorX
	if errors.As(err, &ex) {
		st := ex.GRPCStatus()
		if st.Code() == codes.Internal {
			slog.Error("gRPC internal error", "method", method, "request_id", RequestIDFromContext(ctx), "err", err)
		}
		return st.Err()
	}

	if _, ok := status.FromError(err); ok {
		return err
	}

	normalized := errorsx.FromError(err)
	st := normalized.GRPCStatus()
	if st.Code() == codes.Internal {
		slog.Error("gRPC unhandled error", "method", method, "request_id", RequestIDFromContext(ctx), "err", err)
	}
	return st.Err()
}

func logRPC(ctx context.Context, kind, method string, duration time.Duration, err error) {
	code := status.Code(err)
	attrs := []any{
		"kind", kind,
		"method", method,
		"code", code.String(),
		"duration", duration,
		"request_id", RequestIDFromContext(ctx),
	}
	if err != nil {
		attrs = append(attrs, "err", err)
	}

	switch code {
	case codes.OK:
		if strings.HasPrefix(method, healthMethodPrefix) {
			slog.Debug("gRPC request", attrs...)
			return
		}
		slog.Info("gRPC request", attrs...)
	case codes.Internal, codes.Unknown, codes.DataLoss, codes.Unavailable:
		slog.Error("gRPC request", attrs...)
	default:
		slog.Warn("gRPC request", attrs...)
	}
}

type wrappedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedStream) Context() context.Context {
	return w.ctx
}

func withRequestID(ctx context.Context) context.Context {
	if existing := RequestIDFromContext(ctx); existing != "" {
		return ctx
	}
	var id string
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(MetadataRequestIDKey); len(vals) > 0 {
			candidate := strings.TrimSpace(vals[0])
			if candidate != "" && len(candidate) <= maxRequestIDLen {
				id = candidate
			}
		}
	}
	if id == "" {
		id = newRequestID()
	}
	return context.WithValue(ctx, requestIDCtxKey{}, id)
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-fallback"
	}
	return hex.EncodeToString(b[:])
}
