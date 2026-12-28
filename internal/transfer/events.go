package transfer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
)

// enqueueMoved announces a transfer that is over, or that waits for a person. The other steps are ours.
func enqueueMoved(ctx context.Context, q *transferdb.Queries, t Transfer) error {
	var kind string
	switch {
	case t.Status == StatusCompleted && t.RefundOf != nil:
		kind = transferevents.TransferRefunded
	case t.Status == StatusCompleted:
		kind = transferevents.TransferCompleted
	case t.Status == StatusFailed:
		kind = transferevents.TransferFailed
	case t.Status == StatusInReview:
		kind = transferevents.TransferReviewRequired
	default:
		return nil
	}
	e, err := events.New(kind, t.ID, transferevents.Transfer{
		ID:           t.ID,
		OwnerID:      t.OwnerID,
		FromWalletID: t.FromWalletID,
		ToWalletID:   t.ToWalletID,
		Amount:       t.Amount,
		Currency:     t.Currency,
		FailureCode:  t.FailureCode,
		RefundOf:     t.RefundOf,
	})
	if err != nil {
		return err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event %s: %w", e.Type, err)
	}
	if err := q.InsertOutboxEvent(ctx, transferdb.InsertOutboxEventParams{EventID: e.ID, Subject: e.Type, Payload: payload, TraceContext: telemetry.Carry(ctx)}); err != nil {
		return fmt.Errorf("insert outbox event %s: %w", e.Type, err)
	}
	return nil
}
