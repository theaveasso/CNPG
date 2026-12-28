package transferevents

import (
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	Stream = "TRANSFER"

	TransferCompleted      = "transfer.completed.v1"
	TransferFailed         = "transfer.failed.v1"
	TransferReviewRequired = "transfer.review_required.v1"

	// A refund is a transfer of its own, back to the sender. It has no completed event.
	TransferRefunded = "transfer.refunded.v1"
)

type Transfer struct {
	ID           uuid.UUID  `json:"id"`
	OwnerID      uuid.UUID  `json:"owner_id"`
	FromWalletID uuid.UUID  `json:"from_wallet_id"`
	ToWalletID   uuid.UUID  `json:"to_wallet_id"`
	Amount       int64      `json:"amount"`
	Currency     string     `json:"currency"`
	FailureCode  string     `json:"failure_code,omitempty"`
	RefundOf     *uuid.UUID `json:"refund_of,omitempty"`
}

func StreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:       Stream,
		Subjects:   []string{"transfer.>"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     30 * 24 * time.Hour,
		MaxBytes:   1 << 30,
		Discard:    jetstream.DiscardOld,
		Duplicates: 10 * time.Minute,
	}
}
