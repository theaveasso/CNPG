package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

const (
	// TransferReceived tells the owner of the wallet that got the money. The other events
	// go to the user who did something.
	TransferReceived = "wallet.transfer.received.v1"
	Ping             = "webhook.ping.v1"
)

// EventTypes are the events an endpoint can ask for.
var EventTypes = []string{
	transferevents.TransferCompleted,
	transferevents.TransferFailed,
	transferevents.TransferReviewRequired,
	transferevents.TransferRefunded,
	walletevents.DepositCompleted,
	walletevents.ConversionCompleted,
	TransferReceived,
}

// Subjects are the events noticeFor turns into webhooks, by stream.
var Subjects = map[string][]string{
	transferevents.Stream: {
		transferevents.TransferCompleted,
		transferevents.TransferFailed,
		transferevents.TransferReviewRequired,
		transferevents.TransferRefunded,
	},
	walletevents.Stream: {
		walletevents.DepositCompleted,
		walletevents.TransferCompleted,
		walletevents.ConversionCompleted,
	},
}

var errUndecodable = errors.New("undecodable event")

// Payload is the body of every webhook.
type Payload struct {
	ID        uuid.UUID       `json:"id"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

// Received leaves out who sent the money: a receiver sees only the wallet it came from.
type Received struct {
	TransactionID uuid.UUID  `json:"transaction_id"`
	WalletID      uuid.UUID  `json:"wallet_id"`
	FromWalletID  uuid.UUID  `json:"from_wallet_id"`
	Amount        int64      `json:"amount"`
	Currency      string     `json:"currency"`
	RefundOf      *uuid.UUID `json:"refund_of,omitempty"`
}

type notice struct {
	ownerID uuid.UUID
	payload Payload
}

// noticeFor returns false for events that no endpoint can ask for.
func noticeFor(data []byte) (notice, bool, error) {
	var evt events.Event
	if err := json.Unmarshal(data, &evt); err != nil {
		return notice{}, false, fmt.Errorf("%w: %w", errUndecodable, err)
	}
	if evt.ID == uuid.Nil {
		return notice{}, false, fmt.Errorf("%w: %q has no ID", errUndecodable, evt.Type)
	}

	n := notice{payload: Payload{ID: evt.ID, Type: evt.Type, CreatedAt: evt.OccurredAt, Data: evt.Data}}
	var err error
	switch evt.Type {
	case transferevents.TransferCompleted, transferevents.TransferFailed,
		transferevents.TransferReviewRequired, transferevents.TransferRefunded:
		var t transferevents.Transfer
		err = json.Unmarshal(evt.Data, &t)
		n.ownerID = t.OwnerID
	case walletevents.DepositCompleted:
		var d walletevents.Deposit
		err = json.Unmarshal(evt.Data, &d)
		n.ownerID = d.Wallet.OwnerID
	case walletevents.ConversionCompleted:
		var c walletevents.Conversion
		err = json.Unmarshal(evt.Data, &c)
		n.ownerID = c.From.OwnerID
	case walletevents.TransferCompleted:
		var t walletevents.Transfer
		if err = json.Unmarshal(evt.Data, &t); err != nil {
			break
		}
		n.ownerID, n.payload.Type = t.To.OwnerID, TransferReceived
		n.payload.Data, err = json.Marshal(Received{
			TransactionID: t.TransactionID,
			WalletID:      t.To.ID,
			FromWalletID:  t.From.ID,
			Amount:        t.Amount,
			Currency:      t.To.Currency,
			RefundOf:      t.RefundOf,
		})
	default:
		return notice{}, false, nil
	}
	if err != nil {
		return notice{}, false, fmt.Errorf("%w: %s: %w", errUndecodable, evt.Type, err)
	}
	return n, true, nil
}

func newPing(endpoint uuid.UUID) (Payload, error) {
	evt, err := events.New(Ping, endpoint, map[string]uuid.UUID{"endpoint_id": endpoint})
	if err != nil {
		return Payload{}, err
	}
	return Payload{ID: evt.ID, Type: evt.Type, CreatedAt: evt.OccurredAt, Data: evt.Data}, nil
}

func unknownEventType(t string) bool {
	return !slices.Contains(EventTypes, t)
}
