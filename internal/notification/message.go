package notification

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

type Message struct {
	EventID uuid.UUID
	UserID  uuid.UUID
	To      string
	Subject string
	Body    string
}
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }
func Permanent(err error) error {
	return &PermanentError{Err: err}
}
func compose(evt events.Event) (Message, bool, error) {
	m := Message{EventID: evt.ID}
	switch evt.Type {
	case transferevents.TransferCompleted, transferevents.TransferFailed,
		transferevents.TransferReviewRequired, transferevents.TransferRefunded:
		var t transferevents.Transfer
		if err := json.Unmarshal(evt.Data, &t); err != nil {
			return m, false, Permanent(fmt.Errorf("decode %s: %w", evt.Type, err))
		}
		m.UserID = t.OwnerID
		amount := money(t.Amount, t.Currency)
		switch {
		case evt.Type == transferevents.TransferCompleted:
			m.Subject = "You sent " + amount
			m.Body = "Your transfer went through. Transfer ID: " + t.ID.String()
		case evt.Type == transferevents.TransferReviewRequired:
			m.Subject = "We are checking your transfer of " + amount
			m.Body = "The money is set aside until a person has looked at it. We'll email you when it's decided. Transfer ID: " + t.ID.String()
		case evt.Type == transferevents.TransferRefunded && t.RefundOf != nil:
			m.Subject = "You refunded " + amount
			m.Body = "The money is back with the sender. Refund ID: " + t.ID.String() + ", for transfer " + t.RefundOf.String()
		default:
			what := "transfer"
			if t.RefundOf != nil {
				what = "refund"
			}
			m.Subject = "Your " + what + " of " + amount + " didn't go through"
			m.Body = "Reason: " + strings.ReplaceAll(t.FailureCode, "_", " ") + ". Your money is still in your wallet."
		}
	case walletevents.TransferCompleted:
		var t walletevents.Transfer
		if err := json.Unmarshal(evt.Data, &t); err != nil {
			return m, false, Permanent(fmt.Errorf("decode %s: %w", evt.Type, err))
		}
		m.UserID = t.To.OwnerID
		m.Subject = "You received " + money(t.Amount, t.To.Currency)
		m.Body = "It's in your wallet, ready to spend."
		if t.RefundOf != nil {
			m.Subject = "You got " + money(t.Amount, t.To.Currency) + " back"
			m.Body = "It's a refund of your transfer " + t.RefundOf.String() + ", and it's in your wallet."
		}
	default:
		return m, false, nil
	}
	return m, true, nil
}
func money(amount int64, currency string) string {
	return fmt.Sprintf("%d.%02d %s", amount/100, amount%100, currency)
}
