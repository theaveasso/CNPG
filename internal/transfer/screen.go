package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const codeRiskDeclined = "risk_declined"

// screen decides once, and saves the answer before we hold any money. A retry gets the saved one:
// deciding again could refuse a transfer that already has money on hold.
func (s *Service) screen(ctx context.Context, t Transfer) (risk.Decision, error) {
	saved, err := s.q.GetScreening(ctx, t.ID)
	if err == nil {
		return risk.Decision(saved), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("get screening: %w", err)
	}

	to, err := s.wallet.DescribeWallet(ctx, &walletv1.DescribeWalletRequest{WalletId: t.ToWalletID.String()})
	if err != nil {
		return "", err
	}
	receiver, err := uuid.Parse(to.GetWallet().GetOwnerId())
	if err != nil {
		return "", fmt.Errorf("owner of wallet %s: %w", t.ToWalletID, err)
	}

	var signals risk.Signals
	assessment := risk.Assessment{Decision: risk.Allow, Findings: []risk.Finding{}}
	if t.RefundOf == nil { // a refund only gives back what was already let through
		if signals, err = s.signals(ctx, t, to.GetWallet()); err != nil {
			return "", err
		}
		assessment = risk.Evaluate(s.rules, signals)
	}
	return s.saveScreening(ctx, t, receiver, signals, assessment)
}

func (s *Service) signals(ctx context.Context, t Transfer, to *walletv1.Wallet) (risk.Signals, error) {
	paid, err := s.q.PaidBefore(ctx, transferdb.PaidBeforeParams{OwnerID: t.OwnerID, ToWalletID: t.ToWalletID})
	if err != nil {
		return risk.Signals{}, fmt.Errorf("paid before: %w", err)
	}
	p, known := s.payment(t)
	recent, err := s.velocity.Record(ctx, t.OwnerID, p)
	if err != nil {
		return risk.Signals{}, err
	}
	return risk.Signals{
		Amount:             p.Amount,
		Recent:             recent,
		ReceiverAgeSeconds: int64(time.Since(to.GetCreateTime().AsTime()).Seconds()),
		PaidBefore:         paid,
		RateUnknown:        !known,
	}, nil
}

func (s *Service) saveScreening(ctx context.Context, t Transfer, receiver uuid.UUID, signals risk.Signals, a risk.Assessment) (risk.Decision, error) {
	findings, err := json.Marshal(a.Findings)
	if err != nil {
		return "", fmt.Errorf("encode findings: %w", err)
	}
	numbers, err := json.Marshal(signals)
	if err != nil {
		return "", fmt.Errorf("encode signals: %w", err)
	}

	var saved string
	var added int64
	err = postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		var err error
		added, err = q.InsertScreening(ctx, transferdb.InsertScreeningParams{
			TransferID: t.ID, Decision: string(a.Decision), Findings: findings, Signals: numbers,
		})
		if err != nil {
			return err
		}
		if err := q.SetReceiver(ctx, transferdb.SetReceiverParams{ID: t.ID, ReceiverID: &receiver}); err != nil {
			return err
		}
		saved, err = q.GetScreening(ctx, t.ID)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("save screening: %w", err)
	}
	if added > 0 {
		riskDecisions.WithLabelValues(saved).Inc()
	}
	return risk.Decision(saved), nil
}

func (s *Service) payment(t Transfer) (p risk.Payment, rateKnown bool) {
	cents, known := s.opts.Rates.Cents(t.Amount, t.Currency)
	return risk.Payment{ID: t.ID, Amount: cents, At: t.CreatedAt}, known
}

func (s *Service) history(ctx context.Context, user uuid.UUID, window time.Duration) ([]risk.Payment, error) {
	rows, err := s.q.ListRecent(ctx, transferdb.ListRecentParams{OwnerID: user, WindowSeconds: window.Seconds()})
	if err != nil {
		return nil, fmt.Errorf("list recent transfers: %w", err)
	}
	payments := make([]risk.Payment, len(rows))
	for i, r := range rows {
		cents, _ := s.opts.Rates.Cents(r.Amount, r.Currency)
		payments[i] = risk.Payment{ID: r.ID, Amount: cents, At: r.CreatedAt, Checked: r.Checked}
	}
	return payments, nil
}

// forget gives a failed transfer's share of the limits back. If Redis is down, its copy expires soon anyway.
func (s *Service) forget(ctx context.Context, t Transfer) {
	if t.RefundOf != nil {
		return
	}
	p, _ := s.payment(t)
	if err := s.velocity.Forget(ctx, t.OwnerID, p); err != nil {
		slog.DebugContext(ctx, "forget failed transfer", "id", t.ID, "err", err)
	}
}

type Usage struct {
	Limits risk.Limits
	Recent risk.Recent
}

func (s *Service) Usage(ctx context.Context, user uuid.UUID) (Usage, error) {
	recent, err := s.velocity.Recent(ctx, user)
	return Usage{Limits: s.opts.Limits, Recent: recent}, err
}
