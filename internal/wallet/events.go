package wallet

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/wallet/walletdb"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

func enqueue(ctx context.Context, q *walletdb.Queries, t string, walletID uuid.UUID, data any) error {
	e, err := events.New(t, walletID, data)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("enqueue encode event %s: %w", t, err)
	}
	if err := q.InsertOutboxEvent(ctx, walletdb.InsertOutboxEventParams{EventID: e.ID, Subject: e.Type, Payload: payload, TraceContext: telemetry.Carry(ctx)}); err != nil {
		return fmt.Errorf("enqueue insert outbox event %s: %w", t, err)
	}
	return nil
}

func eventWallet(acc Account) walletevents.Wallet {
	w := walletevents.Wallet{ID: acc.ID, Currency: acc.Currency}
	if acc.OwnerID != nil {
		w.OwnerID = *acc.OwnerID
	}
	return w
}

func eventDeposit(t Transaction, acc Account, amount Money) walletevents.Deposit {
	return walletevents.Deposit{
		TransactionID: t.ID,
		Wallet:        eventWallet(acc),
		Amount:        amount.Amount,
	}
}

func enqueueTransfer(ctx context.Context, q *walletdb.Queries, h Hold) error {
	from, err := q.GetAccount(ctx, h.WalletID)
	if err != nil {
		return fmt.Errorf("get wallet %s: %w", h.WalletID, err)
	}
	to, err := q.GetAccount(ctx, *h.SettledTo)
	if err != nil {
		return fmt.Errorf("get wallet %s: %w", *h.SettledTo, err)
	}
	return enqueue(ctx, q, walletevents.TransferCompleted, from.ID, walletevents.Transfer{
		TransactionID: *h.SettleTxID,
		From:          eventWallet(from),
		To:            eventWallet(to),
		Amount:        h.Amount,
	})
}
