package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const (
	StatusPending   = transferdb.TransferStatusPending
	StatusHeld      = transferdb.TransferStatusHeld
	StatusCompleted = transferdb.TransferStatusCompleted
	StatusFailed    = transferdb.TransferStatusFailed

	// MaxAmount is the wallet's limit too.
	MaxAmount = 100_000_000

	leaseSeconds  = 60
	runTimeout    = 30 * time.Second
	unlockTimeout = 5 * time.Second
	maxKeyLength  = 255
)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

type (
	Transfer = transferdb.Transfer
	Status   = transferdb.TransferStatus
)

type Request struct {
	From     string
	To       string
	Amount   int64
	Currency string
}

type Service struct {
	pool   *pgxpool.Pool
	q      *transferdb.Queries
	wallet Wallet
	signer *authn.Signer
}

func NewService(pool *pgxpool.Pool, wallet Wallet, signer *authn.Signer) *Service {
	return &Service{pool: pool, q: transferdb.New(pool), wallet: wallet, signer: signer}
}

func (s *Service) Create(ctx context.Context, owner uuid.UUID, key string, req Request) (Transfer, error) {
	if key == "" || len(key) > maxKeyLength {
		return Transfer{}, idempotency.ErrKeyRequired
	}
	from, to, err := req.check()
	if err != nil {
		return Transfer{}, err
	}

	err = s.q.CreateTransfer(ctx, transferdb.CreateTransferParams{
		ID:             uuid.New(),
		OwnerID:        owner,
		IdempotencyKey: key,
		FromWalletID:   from,
		ToWalletID:     to,
		Amount:         req.Amount,
		Currency:       req.Currency,
		TraceContext:   telemetry.Carry(ctx),
	})
	if err != nil {
		return Transfer{}, fmt.Errorf("create transfer: %w", err)
	}
	t, err := s.q.GetTransferByKey(ctx, transferdb.GetTransferByKeyParams{OwnerID: owner, IdempotencyKey: key})
	if err != nil {
		return Transfer{}, fmt.Errorf("get transfer: %w", err)
	}
	if t.FromWalletID != from || t.ToWalletID != to || t.Amount != req.Amount || t.Currency != req.Currency {
		return Transfer{}, idempotency.ErrKeyReused
	}
	if finished(t) {
		return t, nil
	}
	return s.resume(ctx, t.ID)
}

func (s *Service) resume(ctx context.Context, id uuid.UUID) (Transfer, error) {
	t, err := s.q.ClaimTransfer(ctx, transferdb.ClaimTransferParams{ID: id, LeaseSeconds: leaseSeconds})
	if errors.Is(err, pgx.ErrNoRows) {
		return Transfer{}, idempotency.ErrInProgress
	}
	if err != nil {
		return Transfer{}, fmt.Errorf("claim transfer %s: %w", id, err)
	}
	defer s.unlock(ctx, id)

	token, err := s.signer.Sign(t.OwnerID, time.Now())
	if err != nil {
		return Transfer{}, err
	}
	ctx, cancel := context.WithTimeout(authn.WithToken(ctx, token), runTimeout)
	defer cancel()
	return s.run(ctx, t)
}

func (s *Service) unlock(ctx context.Context, id uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	if err := s.q.UnlockTransfer(ctx, id); err != nil {
		slog.WarnContext(ctx, "unlock transfer", "id", id, "err", err)
	}
}

func finished(t Transfer) bool {
	return t.Status == StatusCompleted || t.Status == StatusFailed
}

func (r Request) check() (from, to uuid.UUID, err error) {
	var v apperr.ValidationError
	from, err = uuid.Parse(r.From)
	if err != nil {
		v.Add("from", "must be a UUID")
	}
	to, err = uuid.Parse(r.To)
	if err != nil {
		v.Add("to", "must be a UUID")
	} else if from == to {
		v.Add("to", "must be a different wallet")
	}
	switch {
	case r.Amount <= 0:
		v.Add("amount", "must be a positive number of minor units")
	case r.Amount > MaxAmount:
		v.Add("amount", fmt.Sprintf("must be at most %d", MaxAmount))
	}
	if !currencyCode.MatchString(r.Currency) {
		v.Add("currency", "must be a three letter ISO 4217 code, like KHR")
	}
	return from, to, v.Err()
}
