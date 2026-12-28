package webhook

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
)

const (
	StatePending   = "pending"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"

	DefaultPageSize = 20
	MaxPageSize     = 100

	maxAttemptsShown = 50
)

var states = []string{StatePending, StateSucceeded, StateFailed}

type Delivery struct {
	webhookdb.ListDeliveriesRow
	LastAttempt *webhookdb.WebhookAttempt
}

type DeliveryPage struct {
	Deliveries []Delivery
	NextCursor string
}

type DeliveryDetail struct {
	webhookdb.WebhookDelivery
	History []webhookdb.WebhookAttempt // newest first
}

// Deliveries returns the log of one endpoint, newest first.
func (s *Service) Deliveries(ctx context.Context, owner, endpoint uuid.UUID, state, cursor string, limit int) (DeliveryPage, error) {
	var v apperr.ValidationError
	if limit < 1 || limit > MaxPageSize {
		v.Add("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
	}
	params := webhookdb.ListDeliveriesParams{EndpointID: endpoint, PageSize: int32(limit + 1)}
	if state != "" {
		params.State = &state
		if !slices.Contains(states, state) {
			v.Add("state", "must be one of "+strings.Join(states, ", "))
		}
	}
	if cursor != "" {
		before, err := decodeCursor(cursor)
		if err != nil {
			v.Add("cursor", "invalid cursor")
		}
		params.Before = &before
	}
	if err := v.Err(); err != nil {
		return DeliveryPage{}, err
	}
	if _, err := s.Endpoint(ctx, owner, endpoint); err != nil {
		return DeliveryPage{}, err
	}

	rows, err := s.q.ListDeliveries(ctx, params)
	if err != nil {
		return DeliveryPage{}, fmt.Errorf("list deliveries: %w", err)
	}
	var page DeliveryPage
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = encodeCursor(rows[limit-1].ID)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	attempts, err := s.q.LastAttempts(ctx, ids)
	if err != nil {
		return DeliveryPage{}, fmt.Errorf("list last attempts: %w", err)
	}
	last := make(map[uuid.UUID]*webhookdb.WebhookAttempt, len(attempts))
	for i := range attempts {
		last[attempts[i].DeliveryID] = &attempts[i]
	}
	page.Deliveries = make([]Delivery, len(rows))
	for i, row := range rows {
		page.Deliveries[i] = Delivery{ListDeliveriesRow: row, LastAttempt: last[row.ID]}
	}
	return page, nil
}

func (s *Service) Delivery(ctx context.Context, owner, id uuid.UUID) (DeliveryDetail, error) {
	row, err := s.delivery(ctx, owner, id)
	if err != nil {
		return DeliveryDetail{}, err
	}
	attempts, err := s.q.ListAttempts(ctx, webhookdb.ListAttemptsParams{DeliveryID: id, PageSize: maxAttemptsShown})
	if err != nil {
		return DeliveryDetail{}, fmt.Errorf("list attempts: %w", err)
	}
	return DeliveryDetail{WebhookDelivery: row.WebhookDelivery, History: attempts}, nil
}

// Replay sends a delivery again, whatever happened to it before. The receiver gets the same
// ID as the first time.
func (s *Service) Replay(ctx context.Context, owner, id uuid.UUID) error {
	row, err := s.delivery(ctx, owner, id)
	if err != nil {
		return err
	}
	if row.EndpointDisabled {
		return ErrEndpointDisabled
	}
	n, err := s.q.Replay(ctx, id)
	if err != nil {
		return fmt.Errorf("replay delivery: %w", err)
	}
	if n == 0 {
		return ErrBeingSent
	}
	s.wake()
	return nil
}

func (s *Service) delivery(ctx context.Context, owner, id uuid.UUID) (webhookdb.GetDeliveryRow, error) {
	row, err := s.q.GetDelivery(ctx, webhookdb.GetDeliveryParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrDeliveryNotFound
	}
	if err != nil {
		return row, fmt.Errorf("get delivery: %w", err)
	}
	return row, nil
}

func encodeCursor(id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString(id[:])
}

func decodeCursor(cursor string) (uuid.UUID, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.FromBytes(b)
}
