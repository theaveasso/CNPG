package transfer

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Wallet interface {
	PlaceHold(ctx context.Context, req *walletv1.PlaceHoldRequest, opts ...grpc.CallOption) (*walletv1.PlaceHoldResponse, error)
	CaptureHold(ctx context.Context, req *walletv1.CaptureHoldRequest, opts ...grpc.CallOption) (*walletv1.CaptureHoldResponse, error)
	ReleaseHold(ctx context.Context, req *walletv1.ReleaseHoldRequest, opts ...grpc.CallOption) (*walletv1.ReleaseHoldResponse, error)
	DescribeWallet(ctx context.Context, req *walletv1.DescribeWalletRequest, opts ...grpc.CallOption) (*walletv1.DescribeWalletResponse, error)
}

func (s *Service) run(ctx context.Context, t Transfer) (Transfer, error) {
	for {
		var err error
		if t, err = s.advance(ctx, t); err != nil {
			return Transfer{}, err
		}
		if finished(t) || t.Status == StatusInReview {
			return t, nil
		}
	}
}

func (s *Service) advance(ctx context.Context, t Transfer) (moved Transfer, err error) {
	name := stepName(t.Status)
	ctx, span := tracer.Start(ctx, "saga "+name, trace.WithAttributes(attribute.String("transfer.id", t.ID.String())))
	defer func() {
		if err != nil {
			span.SetStatus(otelcodes.Error, err.Error())
			stepErrors.WithLabelValues(name).Inc()
		}
		span.End()
	}()

	next, reason, err := s.step(ctx, t)
	if err != nil {
		return Transfer{}, fmt.Errorf("transfer %s is %s: %w", t.ID, t.Status, err)
	}
	moved, err = s.move(ctx, t, next, reason)
	if err != nil {
		return Transfer{}, fmt.Errorf("move transfer to %s: %w", next, err)
	}
	if finished(moved) {
		transfersFinished.WithLabelValues(string(moved.Status)).Inc()
		if !moved.ReviewExpiresAt.Valid {
			transferDuration.WithLabelValues(string(moved.Status)).Observe(moved.UpdatedAt.Sub(moved.CreatedAt).Seconds())
		}
	}
	if moved.Status == StatusFailed {
		s.forget(ctx, moved)
	}
	return moved, nil
}

func stepName(s Status) string {
	switch s {
	case StatusPending:
		return "hold"
	case StatusInReview:
		return "review"
	case StatusReleasing:
		return "release"
	default:
		return "capture"
	}
}

func (s *Service) move(ctx context.Context, t Transfer, next Status, reason string) (Transfer, error) {
	var moved Transfer
	err := postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		var err error
		moved, err = q.MoveTransfer(ctx, transferdb.MoveTransferParams{
			ID:            t.ID,
			FromStatus:    t.Status,
			Status:        next,
			FailureCode:   reason,
			ReviewSeconds: s.opts.ReviewTimeout.Seconds(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return idempotency.ErrInProgress // someone else moved it first
		}
		if err != nil {
			return err
		}
		if t.Status == StatusInReview {
			if err := q.InsertVerdict(ctx, transferdb.InsertVerdictParams{TransferID: t.ID, Decision: verdictExpire}); err != nil {
				return err
			}
			riskDecisions.WithLabelValues(verdictExpire).Inc()
		}
		return enqueueMoved(ctx, q, moved)
	})
	return moved, err
}

func (s *Service) step(ctx context.Context, t Transfer) (next Status, reason string, err error) {
	switch t.Status {
	case StatusPending:
		// A copy from before the risk checks can have placed the hold already, so refusing goes
		// through a release.
		decision, err := s.screen(ctx, t)
		if reason, refused := refusal(err); refused {
			return StatusReleasing, reason, nil
		}
		if err != nil {
			return "", "", err
		}
		if decision == risk.Deny {
			return StatusReleasing, codeRiskDeclined, nil
		}

		err = s.hold(ctx, t)
		if reason, refused := refusal(err); refused {
			return StatusFailed, reason, nil
		}
		if err != nil {
			return "", "", err
		}
		if decision == risk.Review {
			return StatusInReview, "", nil
		}
		return StatusHeld, "", nil

	case StatusInReview: // only claimed once the review has expired
		return StatusReleasing, codeReviewExpired, nil

	case StatusReleasing:
		return StatusFailed, t.FailureCode, s.release(ctx, t)
	}

	err = s.capture(ctx, t)
	if reason, refused := refusal(err); refused {
		return StatusReleasing, reason, nil
	}
	return StatusCompleted, "", err
}

func (s *Service) hold(ctx context.Context, t Transfer) error {
	req := &walletv1.PlaceHoldRequest{
		HoldId:   t.ID.String(),
		WalletId: t.FromWalletID.String(),
		Amount:   &walletv1.Money{AmountMinor: t.Amount, Currency: t.Currency},
	}
	if t.RefundOf != nil {
		req.RefundOfHoldId = t.RefundOf.String()
	}
	_, err := s.wallet.PlaceHold(ctx, req)
	return err
}

func (s *Service) capture(ctx context.Context, t Transfer) error {
	_, err := s.wallet.CaptureHold(ctx, &walletv1.CaptureHoldRequest{
		HoldId:     t.ID.String(),
		ToWalletId: t.ToWalletID.String(),
	})
	return err
}

func (s *Service) release(ctx context.Context, t Transfer) error {
	_, err := s.wallet.ReleaseHold(ctx, &walletv1.ReleaseHoldRequest{HoldId: t.ID.String()})
	if status.Code(err) == codes.NotFound {
		return nil // refused before there was a hold
	}
	return err
}

func refusal(err error) (reason string, refused bool) {
	s := status.Convert(err)
	switch s.Code() {
	case codes.InvalidArgument:
		reason = "invalid_wallet"
	case codes.NotFound:
		reason = "not_found"
	case codes.AlreadyExists:
		reason = "conflict"
	case codes.FailedPrecondition:
		reason = "refused"
	default:
		return "", false
	}
	for _, d := range s.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			reason = info.GetReason()
		}
	}
	return reason, true
}
