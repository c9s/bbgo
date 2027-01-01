package grpc

import (
	"context"
	"crypto/subtle"
	"runtime/debug"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// coreRPCMethodPrefix is the gRPC full-method prefix for every RPC on
// CoreRPCService. Only calls under this prefix are gated/audited;
// MarketDataService/TradingService/UserDataService are unaffected.
const coreRPCMethodPrefix = "/" + "bbgo.CoreRPCService" + "/"

// CoreRPCInterceptor enforces a shared bearer token on every call to
// CoreRPCService (list and invoke alike) and logs every call that
// reaches it, successful or not — this is the audit log for core RPC
// invocations.
func CoreRPCInterceptor(token string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		if !strings.HasPrefix(info.FullMethod, coreRPCMethodPrefix) {
			return handler(ctx, req)
		}

		if err := checkToken(ctx, token); err != nil {
			log.WithField("method", info.FullMethod).Warn("core rpc: rejected unauthenticated call")
			return nil, err
		}

		start := time.Now()
		resp, err := handler(ctx, req)

		entry := log.WithFields(log.Fields{
			"method":   info.FullMethod,
			"duration": time.Since(start),
		})
		if err != nil {
			entry.WithError(err).Warn("core rpc: call failed")
		} else {
			entry.Info("core rpc: call completed")
		}

		return resp, err
	}
}

// RecoveryUnaryInterceptor turns a panic in a unary handler into a
// codes.Internal error. grpc-go does not recover handler panics, so without it
// a single bad request takes down the whole process, strategies included.
func RecoveryUnaryInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp, err = nil, recoveredError(info.FullMethod, r)
		}
	}()

	return handler(ctx, req)
}

// RecoveryStreamInterceptor is RecoveryUnaryInterceptor for streaming handlers.
// It only covers the handler's own goroutine, not the exchange streams that the
// handler starts.
func RecoveryStreamInterceptor(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = recoveredError(info.FullMethod, r)
		}
	}()

	return handler(srv, ss)
}

// recoveredError logs the panic with its stack and returns an error that does
// not expose the panic value to the caller.
func recoveredError(method string, r interface{}) error {
	log.WithField("method", method).Errorf("grpc: panic recovered: %v\n%s", r, debug.Stack())
	return status.Error(codes.Internal, "internal server error")
}

func checkToken(ctx context.Context, token string) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing authorization metadata")
	}

	values := md.Get("authorization")
	if len(values) == 0 {
		return status.Error(codes.Unauthenticated, "missing authorization token")
	}

	given := strings.TrimPrefix(values[0], "Bearer ")
	if subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
		return status.Error(codes.Unauthenticated, "invalid authorization token")
	}

	return nil
}
