package transfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const (
	verdictApprove = "approve"
	verdictReject  = "reject"
	verdictExpire  = "expire"

	codeReviewRejected = "review_rejected"
	codeReviewExpired  = "review_expired"

	maxNoteLength = 1000
)

var (
	ErrTransferNotFound = fmt.Errorf("transfer not found: %w", apperr.ErrNotFound)
	ErrNotInReview      = fmt.Errorf("%w: this transfer is not waiting for a review", apperr.ErrConflict)
	ErrOwnTransfer      = fmt.Errorf("%w: you can't review a transfer you send or receive", apperr.ErrForbidden)
)

type Verdict struct {
	Approve  bool
	Reviewer uuid.UUID
	Note     string
}

type Decision = transferdb.RiskDecision

type Review struct {
	Transfer
	Decisions []Decision
}

func (s *Service) Decide(ctx context.Context, id string, v Verdict) (Review, error) {
	var invalid apperr.ValidationError
	if v.Note == "" || utf8.RuneCountInString(v.Note) > maxNoteLength {
		invalid.Add("note", fmt.Sprintf("say why, in 1 to %d characters", maxNoteLength))
	}
	if err := invalid.Err(); err != nil {
		return Review{}, err
	}
	t, err := s.find(ctx, id)
	if err != nil {
		return Review{}, err
	}
	if v.Reviewer == t.OwnerID || (t.ReceiverID != nil && v.Reviewer == *t.ReceiverID) {
		return Review{}, ErrOwnTransfer
	}

	next, code, decision := StatusHeld, "", verdictApprove
	if !v.Approve {
		next, code, decision = StatusReleasing, codeReviewRejected, verdictReject
	}
	err = postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		var err error
		t, err = q.DecideReview(ctx, transferdb.DecideReviewParams{ID: t.ID, Status: next, FailureCode: code})
		if err != nil {
			return err
		}
		err = q.InsertVerdict(ctx, transferdb.InsertVerdictParams{
			TransferID: t.ID, Decision: decision, DecidedBy: &v.Reviewer, Note: v.Note,
		})
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{
			Actor: audit.User(v.Reviewer), Action: "transfer." + decision, Target: "transfer:" + t.ID.String(),
			Details: map[string]any{"amount": t.Amount, "currency": t.Currency, "note": v.Note},
		})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.decided(ctx, id, v.Reviewer, decision)
	}
	if err != nil {
		return Review{}, fmt.Errorf("decide review of %s: %w", id, err)
	}
	riskDecisions.WithLabelValues(decision).Inc()

	// The verdict is saved. If this fails, the worker carries it out.
	if _, err := s.resume(ctx, t.ID); err != nil && !errors.Is(err, idempotency.ErrInProgress) {
		slog.WarnContext(ctx, "review decided, but the transfer is unfinished, will retry", "id", t.ID, "err", err)
	}
	return s.Review(ctx, id)
}

// decided answers a verdict that came too late. The same one again, from the same reviewer, is a retry.
func (s *Service) decided(ctx context.Context, id string, reviewer uuid.UUID, decision string) (Review, error) {
	r, err := s.Review(ctx, id)
	if err != nil {
		return Review{}, err
	}
	last := len(r.Decisions) - 1
	if last < 0 || r.Decisions[last].Decision != decision || *r.Decisions[last].DecidedBy != reviewer {
		return Review{}, ErrNotInReview
	}
	return r, nil
}

func (s *Service) Review(ctx context.Context, id string) (Review, error) {
	t, err := s.find(ctx, id)
	if err != nil {
		return Review{}, err
	}
	reviews, err := s.withDecisions(ctx, []Transfer{t})
	if err != nil {
		return Review{}, err
	}
	return reviews[0], nil
}

// Reviews returns the transfers waiting for a person, the ones that expire first in front.
func (s *Service) Reviews(ctx context.Context, limit int) ([]Review, error) {
	if err := checkLimit(limit); err != nil {
		return nil, err
	}
	waiting, err := s.q.ListInReview(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list reviews: %w", err)
	}
	return s.withDecisions(ctx, waiting)
}

func (s *Service) withDecisions(ctx context.Context, transfers []Transfer) ([]Review, error) {
	reviews := make([]Review, len(transfers))
	ids := make([]uuid.UUID, len(transfers))
	index := make(map[uuid.UUID]int, len(transfers))
	for i, t := range transfers {
		reviews[i].Transfer, ids[i], index[t.ID] = t, t.ID, i
	}
	decisions, err := s.q.ListDecisions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	for _, d := range decisions {
		r := &reviews[index[d.TransferID]]
		r.Decisions = append(r.Decisions, d)
	}
	return reviews, nil
}

func (s *Service) find(ctx context.Context, id string) (Transfer, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return Transfer{}, ErrTransferNotFound
	}
	t, err := s.q.GetTransfer(ctx, uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return Transfer{}, ErrTransferNotFound
	}
	if err != nil {
		return Transfer{}, fmt.Errorf("get transfer %s: %w", id, err)
	}
	return t, nil
}
