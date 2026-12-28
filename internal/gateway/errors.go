package gateway

import (
	"fmt"
	"net/http"

	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	errRateLimited     = httpx.NewError(http.StatusTooManyRequests, "rate_limited", "too many requests, try again after Retry-After seconds")
	errBodyTooLarge    = httpx.NewError(http.StatusRequestEntityTooLarge, "body_too_large", "body must be at most 65536 bytes")
	errBadKey          = httpx.NewError(http.StatusUnprocessableEntity, "idempotency_key_required", idempotency.ErrKeyRequired.Error())
	errNotUTF8         = httpx.NewError(http.StatusBadRequest, "bad_request", "the URL must be UTF-8")
	errUpstreamTimeout = httpx.NewError(http.StatusGatewayTimeout, "upstream_timeout", "the service took too long to answer")
	errUpstreamDown    = httpx.NewError(http.StatusBadGateway, "upstream_unavailable", "the service is unavailable")
)

type httpError struct {
	status int
	code   string
}

var fromCode = map[codes.Code]httpError{
	codes.InvalidArgument:    {http.StatusUnprocessableEntity, "invalid_input"},
	codes.Aborted:            {http.StatusConflict, "request_in_progress"},
	codes.FailedPrecondition: {http.StatusUnprocessableEntity, "failed_precondition"},
	codes.NotFound:           {http.StatusNotFound, "not_found"},
	codes.AlreadyExists:      {http.StatusConflict, "conflict"},
	codes.Unauthenticated:    {http.StatusUnauthorized, "unauthenticated"},
	codes.PermissionDenied:   {http.StatusForbidden, "forbidden"},
}

func fromRPC(err error) error {
	s, ok := status.FromError(err)
	if err == nil || !ok {
		return err
	}

	switch s.Code() {
	case codes.DeadlineExceeded:
		return errUpstreamTimeout
	case codes.Unavailable:
		return fmt.Errorf("%w: %s", errUpstreamDown, s.Message())
	}

	to, known := fromCode[s.Code()]
	if !known {
		return fmt.Errorf("rpc: %s: %s", s.Code(), s.Message())
	}

	for _, detail := range s.Details() {
		switch d := detail.(type) {
		case *errdetails.BadRequest:
			var v apperr.ValidationError
			for _, f := range d.GetFieldViolations() {
				v.Add(f.GetField(), f.GetDescription())
			}
			if err := v.Err(); err != nil {
				return err
			}
		case *errdetails.ErrorInfo:
			to.code = d.GetReason()
		}
	}
	return httpx.NewError(to.status, to.code, s.Message())
}
