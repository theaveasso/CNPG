package transfer

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

var (
	ErrNotReceiver    = fmt.Errorf("%w: only the receiver can refund a transfer", apperr.ErrForbidden)
	ErrRefundOfRefund = apperr.NewRule("refund_of_refund", "a refund can't be refunded, send a new transfer instead")
	ErrRefundTooBig   = apperr.NewRule("refund_too_big", "refunds can't add up to more than the transfer")
)

// Refund sends some of a completed transfer back, as a transfer of its own. A nil amount means
// everything that isn't refunded yet.
func (s *Service) Refund(ctx context.Context, user uuid.UUID, key, id string, amount *int64) (Transfer, error) {
	if key == "" || len(key) > maxKeyLength {
		return Transfer{}, idempotency.ErrKeyRequired
	}
	if amount != nil && *amount <= 0 {
		var v apperr.ValidationError
		v.Add("amount", "must be a positive number of minor units")
		return Transfer{}, v.Err()
	}
	original, err := s.refundable(ctx, user, id)
	if err != nil {
		return Transfer{}, err
	}

	var refund Transfer
	err = postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if _, err := q.LockTransfer(ctx, original.ID); err != nil {
			return fmt.Errorf("lock transfer: %w", err)
		}
		byKey := transferdb.GetTransferByKeyParams{OwnerID: user, IdempotencyKey: key}
		var err error
		refund, err = q.GetTransferByKey(ctx, byKey)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		sums, err := q.SumRefunds(ctx, []uuid.UUID{original.ID})
		if err != nil {
			return fmt.Errorf("sum refunds: %w", err)
		}
		left := original.Amount
		if len(sums) > 0 {
			left -= sums[0].Claimed
		}
		give := left
		if amount != nil {
			give = *amount
		}
		if left == 0 || give > left {
			return ErrRefundTooBig
		}
		err = q.CreateTransfer(ctx, transferdb.CreateTransferParams{
			ID:             uuid.New(),
			OwnerID:        user,
			IdempotencyKey: key,
			FromWalletID:   original.ToWalletID,
			ToWalletID:     original.FromWalletID,
			Amount:         give,
			Currency:       original.Currency,
			TraceContext:   telemetry.Carry(ctx),
			RefundOf:       &original.ID,
		})
		if err != nil {
			return err
		}
		refund, err = q.GetTransferByKey(ctx, byKey)
		return err
	})
	if errors.Is(err, ErrRefundTooBig) {
		return Transfer{}, ErrRefundTooBig
	}
	if err != nil {
		return Transfer{}, fmt.Errorf("refund %s: %w", id, err)
	}
	if refund.RefundOf == nil || *refund.RefundOf != original.ID || (amount != nil && refund.Amount != *amount) {
		return Transfer{}, idempotency.ErrKeyReused
	}
	return s.start(ctx, refund)
}

func (s *Service) refundable(ctx context.Context, user uuid.UUID, id string) (Transfer, error) {
	t, err := s.find(ctx, id)
	if err != nil {
		return Transfer{}, err
	}
	if t.OwnerID == user {
		return Transfer{}, ErrNotReceiver
	}
	if t.Status != StatusCompleted {
		return Transfer{}, ErrTransferNotFound
	}
	receiver, err := s.receiver(ctx, t)
	if err != nil {
		return Transfer{}, err
	}
	if receiver != user {
		return Transfer{}, ErrTransferNotFound
	}
	if t.RefundOf != nil {
		return Transfer{}, ErrRefundOfRefund
	}
	return t, nil
}

// receiver asks the wallet about transfers from before we saved who receives them.
func (s *Service) receiver(ctx context.Context, t Transfer) (uuid.UUID, error) {
	if t.ReceiverID != nil {
		return *t.ReceiverID, nil
	}
	walletCtx, err := s.actFor(ctx, t.OwnerID)
	if err != nil {
		return uuid.Nil, err
	}
	resp, err := s.wallet.DescribeWallet(walletCtx, &walletv1.DescribeWalletRequest{WalletId: t.ToWalletID.String()})
	if err != nil {
		return uuid.Nil, fmt.Errorf("receiver of %s: %w", t.ID, err)
	}
	id, err := uuid.Parse(resp.GetWallet().GetOwnerId())
	if err != nil {
		return uuid.Nil, fmt.Errorf("receiver of %s: %w", t.ID, err)
	}
	if err := s.q.SetReceiver(ctx, transferdb.SetReceiverParams{ID: t.ID, ReceiverID: &id}); err != nil {
		return uuid.Nil, fmt.Errorf("save receiver of %s: %w", t.ID, err)
	}
	return id, nil
}
