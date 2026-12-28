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
	"github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/money"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const (
	StatusPending   = transferdb.TransferStatusPending
	StatusInReview  = transferdb.TransferStatusInReview
	StatusHeld      = transferdb.TransferStatusHeld
	StatusReleasing = transferdb.TransferStatusReleasing
	StatusCompleted = transferdb.TransferStatusCompleted
	StatusFailed    = transferdb.TransferStatusFailed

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

type Options struct {
	Redis         *redis.Client // counts what each user sent lately
	Limits        risk.Limits
	Rates         risk.Rates
	ReviewTimeout time.Duration // then a transfer in review fails, and the money goes back
}

type Service struct {
	pool     *pgxpool.Pool
	q        *transferdb.Queries
	wallet   Wallet
	signer   *authn.Signer
	opts     Options
	rules    []risk.Rule
	velocity *risk.Velocity
}

func NewService(pool *pgxpool.Pool, wallet Wallet, signer *authn.Signer, opts Options) *Service {
	s := &Service{pool: pool, q: transferdb.New(pool), wallet: wallet, signer: signer, opts: opts, rules: risk.Rules(opts.Limits)}
	s.velocity = risk.NewVelocity(opts.Redis, opts.Limits, s.history)
	return s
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
	if t.RefundOf != nil || t.FromWalletID != from || t.ToWalletID != to || t.Amount != req.Amount || t.Currency != req.Currency {
		return Transfer{}, idempotency.ErrKeyReused
	}
	return s.start(ctx, t)
}

func (s *Service) start(ctx context.Context, t Transfer) (Transfer, error) {
	if finished(t) || t.Status == StatusInReview {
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
	defer s.unlock(ctx, id, t.LockedUntil)

	ctx, err = s.actFor(ctx, t.OwnerID)
	if err != nil {
		return Transfer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	return s.run(ctx, t)
}

func (s *Service) actFor(ctx context.Context, user uuid.UUID) (context.Context, error) {
	token, err := s.signer.Sign(user, time.Now())
	if err != nil {
		return nil, err
	}
	return authn.WithToken(ctx, token), nil
}

func (s *Service) unlock(ctx context.Context, id uuid.UUID, lease time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	if err := s.q.UnlockTransfer(ctx, transferdb.UnlockTransferParams{ID: id, LockedUntil: lease}); err != nil {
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
	case r.Amount > money.MaxAmount(r.Currency):
		v.Add("amount", fmt.Sprintf("must be at most %d", money.MaxAmount(r.Currency)))
	}
	if !currencyCode.MatchString(r.Currency) {
		v.Add("currency", "must be a three letter ISO 4217 code, like KHR")
	}
	return from, to, v.Err()
}
