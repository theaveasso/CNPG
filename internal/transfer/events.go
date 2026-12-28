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

func enqueueFinished(ctx context.Context, q *transferdb.Queries, t Transfer) error {
	kind := transferevents.TransferCompleted
	if t.Status == StatusFailed {
		kind = transferevents.TransferFailed
	}
	e, err := events.New(kind, t.ID, transferevents.Transfer{
		ID:           t.ID,
		OwnerID:      t.OwnerID,
		FromWalletID: t.FromWalletID,
		ToWalletID:   t.ToWalletID,
		Amount:       t.Amount,
		Currency:     t.Currency,
		FailureCode:  t.FailureCode,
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
