package server

import (
	"context"
	"path"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	jobschedv1 "github.com/whynotramaa/jobsched/gen/jobsched/v1"
	"github.com/whynotramaa/jobsched/internal/clock"
	"github.com/whynotramaa/jobsched/internal/config"
	"github.com/whynotramaa/jobsched/internal/metrics"
)

// Observe records gRPC metrics and applies a server-side deadline to every RPC.
func Observe(m *metrics.Scheduler, timeout, maxWait time.Duration) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		d := timeout
		if cr, ok := req.(*jobschedv1.ClaimRequest); ok {
			d += min(cr.GetWait().AsDuration(), maxWait)
		}
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		start := time.Now()
		resp, err := handler(ctx, req)
		method := path.Base(info.FullMethod)
		m.GRPCHandling.WithLabelValues(method).Observe(time.Since(start).Seconds())
		m.GRPCHandled.WithLabelValues(method, status.Code(err).String()).Inc()
		return resp, err
	}
}

// ChaosServer delays calls and drops responses after the handler committed. Worker RPCs only.
func ChaosServer(f config.Faults) grpc.UnaryServerInterceptor {
	r := clock.NewRand(f.Seed)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !strings.HasPrefix(info.FullMethod, "/jobsched.v1.WorkerService/") {
			return handler(ctx, req)
		}
		if f.DelayRate > 0 && r.Float64() < f.DelayRate {
			t := time.NewTimer(f.Delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, status.Error(codes.DeadlineExceeded, "chaos: delayed past deadline")
			case <-t.C:
			}
		}
		resp, err := handler(ctx, req)
		if err == nil && f.DropResponseRate > 0 && r.Float64() < f.DropResponseRate {
			return nil, status.Error(codes.Unavailable, "chaos: response dropped")
		}
		return resp, err
	}
}

// ChaosClient fails calls before they are sent and delays them. Used by workers in chaos mode.
func ChaosClient(f config.Faults) grpc.UnaryClientInterceptor {
	r := clock.NewRand(f.Seed)
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if f.DropRequestRate > 0 && r.Float64() < f.DropRequestRate {
			return status.Error(codes.Unavailable, "chaos: request dropped")
		}
		if f.DelayRate > 0 && r.Float64() < f.DelayRate {
			t := time.NewTimer(f.Delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return status.Error(codes.DeadlineExceeded, "chaos: delayed past deadline")
			case <-t.C:
			}
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
