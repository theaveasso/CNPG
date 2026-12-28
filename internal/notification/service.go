package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/auth/authevents"
	"github.com/theaveasso/cnpg/internal/notification/notificationdb"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

const maxNewsAge = 24 * time.Hour

var (
	ErrBadEvent = errors.New("event cannot be read")
	ErrUnknown  = errors.New("not in the address book yet")
)

type Service struct {
	q      *notificationdb.Queries
	mailer Mailer
}

func NewService(pool *pgxpool.Pool, mailer Mailer) *Service {
	return &Service{q: notificationdb.New(pool), mailer: mailer}
}

func (s *Service) Handle(ctx context.Context, e events.Event) error {
	switch e.Type {
	case authevents.UserRegistered:
		u, err := decode[authevents.User](e)
		if err != nil {
			return err
		}
		return s.q.SaveUser(ctx, notificationdb.SaveUserParams{ID: u.ID, Email: u.Email})

	case walletevents.WalletCreated:
		w, err := decode[walletevents.Wallet](e)
		if err != nil {
			return err
		}
		return s.q.SaveWallet(ctx, notificationdb.SaveWalletParams{ID: w.ID, OwnerID: w.OwnerID})

	case walletevents.DepositCompleted:
		d, err := decode[walletevents.Deposit](e)
		if err != nil {
			return err
		}
		return s.queue(ctx, e, d.Wallet.OwnerID, depositMessage(d.Amount, d.Wallet.Currency))

	case transferevents.TransferCompleted:
		t, err := decode[transferevents.Transfer](e)
		if err != nil {
			return err
		}
		return errors.Join(
			s.queue(ctx, e, t.OwnerID, sentMessage(t.Amount, t.Currency)),
			s.queueForWallet(ctx, e, t.ToWalletID, receivedMessage(t.Amount, t.Currency)),
		)
	}
	return nil
}

func (s *Service) queueForWallet(ctx context.Context, e events.Event, walletID uuid.UUID, m message) error {
	owner, err := s.q.GetWalletOwner(ctx, walletID)
	if errors.Is(err, pgx.ErrNoRows) {
		if isOld(e) {
			return nil
		}
		return fmt.Errorf("wallet %s: %w", walletID, ErrUnknown)
	}
	if err != nil {
		return fmt.Errorf("get owner of wallet %s: %w", walletID, err)
	}
	return s.queue(ctx, e, owner, m)
}

func (s *Service) queue(ctx context.Context, e events.Event, userID uuid.UUID, m message) error {
	if isOld(e) {
		return nil
	}
	email, err := s.q.GetUserEmail(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("user %s: %w", userID, ErrUnknown)
	}
	if err != nil {
		return fmt.Errorf("get email of user %s: %w", userID, err)
	}
	err = s.q.QueueEmail(ctx, notificationdb.QueueEmailParams{
		EventID:   e.ID,
		UserID:    userID,
		Recipient: email,
		Subject:   m.subject,
		Body:      m.body,
	})
	if err != nil {
		return fmt.Errorf("queue email for event %s: %w", e.ID, err)
	}
	return nil
}

func isOld(e events.Event) bool {
	return time.Since(e.OccurredAt) > maxNewsAge
}

func decode[T any](e events.Event) (T, error) {
	var data T
	if err := json.Unmarshal(e.Data, &data); err != nil {
		return data, fmt.Errorf("%w: %s %s: %w", ErrBadEvent, e.Type, e.ID, err)
	}
	return data, nil
}
