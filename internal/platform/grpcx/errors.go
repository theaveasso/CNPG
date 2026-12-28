package grpcx

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

const Domain = "payment"

func ToStatus(err error) *status.Status {
	if s, ok := status.FromError(err); ok {
		return s
	}

	var valErr *apperr.ValidationError
	var ruleErr *apperr.RuleError

	switch {
	case errors.As(err, &valErr):
		return withDetails(codes.InvalidArgument, err.Error(), fieldViolation(valErr))
	case errors.As(err, &ruleErr):
		return withDetails(codes.FailedPrecondition, err.Error(), errInfo(ruleErr.Code, Domain))
	case errors.Is(err, apperr.ErrNotFound):
		return status.New(codes.NotFound, err.Error())
	case errors.Is(err, apperr.ErrConflict):
		return status.New(codes.AlreadyExists, err.Error())
	case errors.Is(err, apperr.ErrUnauthenticated):
		return status.New(codes.Unauthenticated, err.Error())
	case errors.Is(err, apperr.ErrForbidden):
		return status.New(codes.PermissionDenied, err.Error())
	case errors.Is(err, idempotency.ErrKeyReused):
		return withDetails(codes.FailedPrecondition, err.Error(), errInfo("idempotency_key_reused", Domain))
	case errors.Is(err, idempotency.ErrInProgress):
		return status.New(codes.Aborted, err.Error())
	case errors.Is(err, idempotency.ErrKeyRequired):
		return withDetails(codes.InvalidArgument, err.Error(), errInfo("idempotency_key_required", Domain))
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return status.FromContextError(err)
	default:
		return status.New(codes.Internal, "internal error")
	}
}

func withDetails(c codes.Code, m string, d ...protoadapt.MessageV1) *status.Status {
	s, err := status.New(c, m).WithDetails(d...)
	if err != nil {
		return status.New(c, m)
	}
	return s
}

func fieldViolation(v *apperr.ValidationError) *errdetails.BadRequest {
	br := &errdetails.BadRequest{}
	for _, f := range slices.Sorted(maps.Keys(v.Fields)) {
		br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{
			Field:       f,
			Description: v.Fields[f],
		})
	}
	return br
}

func errInfo(c, d string) *errdetails.ErrorInfo {
	return &errdetails.ErrorInfo{Reason: c, Domain: d}
}
