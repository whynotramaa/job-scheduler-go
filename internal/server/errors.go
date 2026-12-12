package server

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whynotramaa/jobsched/internal/store"
)

const errorDomain = "jobsched.v1"

const (
	ReasonValidation       = "VALIDATION"
	ReasonNotFound         = "NOT_FOUND"
	ReasonStaleFence       = "STALE_FENCE"
	ReasonNotCancellable   = "NOT_CANCELLABLE"
	ReasonIdempotencyReuse = "IDEMPOTENCY_KEY_REUSED"
	ReasonStoreUnavailable = "STORE_UNAVAILABLE"
	ReasonInvariant        = "INVARIANT"
)

func statusErr(c codes.Code, reason, msg string) error {
	st := status.New(c, msg)
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: errorDomain}); err == nil {
		st = d
	}
	return st.Err()
}

func invalid(msg string) error { return statusErr(codes.InvalidArgument, ReasonValidation, msg) }

func toStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return statusErr(codes.NotFound, ReasonNotFound, err.Error())
	case errors.Is(err, store.ErrStaleFence):
		return statusErr(codes.FailedPrecondition, ReasonStaleFence, err.Error())
	case errors.Is(err, store.ErrNotCancellable):
		return statusErr(codes.FailedPrecondition, ReasonNotCancellable, err.Error())
	case errors.Is(err, store.ErrIdempotencyConflict):
		return statusErr(codes.AlreadyExists, ReasonIdempotencyReuse, err.Error())
	case errors.Is(err, store.ErrInternalInvariant):
		return statusErr(codes.Internal, ReasonInvariant, err.Error())
	case errors.Is(err, store.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return statusErr(codes.Unavailable, ReasonStoreUnavailable, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}

// Reason extracts the ErrorInfo reason from a gRPC error, or "".
func Reason(err error) string {
	st, ok := status.FromError(err)
	if !ok {
		return ""
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}
