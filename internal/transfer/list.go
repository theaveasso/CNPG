package transfer

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/transfer/transferdb"
)

const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// A View is a transfer, and how much of it was given back.
type View struct {
	Transfer
	Refunded int64
}

type ListRequest struct {
	Received bool
	Status   Status // empty means any
	Cursor   string
	Limit    int
}

type Page struct {
	Transfers  []View
	NextCursor string
}

// Get shows a transfer to its sender, and to its receiver once the money has arrived.
func (s *Service) Get(ctx context.Context, user uuid.UUID, id string) (View, error) {
	t, err := s.find(ctx, id)
	if err != nil {
		return View{}, err
	}
	if t.OwnerID != user {
		if t.Status != StatusCompleted {
			return View{}, ErrTransferNotFound
		}
		receiver, err := s.receiver(ctx, t)
		if err != nil {
			return View{}, err
		}
		if receiver != user {
			return View{}, ErrTransferNotFound
		}
	}
	views, err := s.withRefunds(ctx, []Transfer{t})
	if err != nil {
		return View{}, err
	}
	return views[0], nil
}

func (s *Service) List(ctx context.Context, user uuid.UUID, req ListRequest) (Page, error) {
	if err := checkLimit(req.Limit); err != nil {
		return Page{}, err
	}
	var v apperr.ValidationError
	if req.Received && req.Status != "" && req.Status != StatusCompleted {
		v.Add("status", "a transfer you receive is always completed")
	}
	before, beforeID, err := decodeCursor(req.Cursor)
	if err != nil {
		v.Add("cursor", "invalid cursor")
	}
	if err := v.Err(); err != nil {
		return Page{}, err
	}

	var rows []Transfer
	size := int32(req.Limit + 1)
	if req.Received {
		rows, err = s.q.ListReceived(ctx, transferdb.ListReceivedParams{ReceiverID: user, BeforeTime: before, BeforeID: beforeID, PageSize: size})
	} else {
		rows, err = s.q.ListSent(ctx, transferdb.ListSentParams{
			OwnerID:    user,
			Status:     transferdb.NullTransferStatus{TransferStatus: req.Status, Valid: req.Status != ""},
			BeforeTime: before,
			BeforeID:   beforeID,
			PageSize:   size,
		})
	}
	if err != nil {
		return Page{}, fmt.Errorf("list transfers: %w", err)
	}
	var page Page
	if len(rows) > req.Limit {
		rows = rows[:req.Limit]
		page.NextCursor = encodeCursor(rows[req.Limit-1])
	}
	page.Transfers, err = s.withRefunds(ctx, rows)
	return page, err
}

func (s *Service) withRefunds(ctx context.Context, transfers []Transfer) ([]View, error) {
	views := make([]View, len(transfers))
	ids := make([]uuid.UUID, len(transfers))
	for i, t := range transfers {
		views[i].Transfer, ids[i] = t, t.ID
	}
	sums, err := s.q.SumRefunds(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("sum refunds: %w", err)
	}
	refunded := make(map[uuid.UUID]int64, len(sums))
	for _, sum := range sums {
		refunded[sum.TransferID] = sum.Refunded
	}
	for i := range views {
		views[i].Refunded = refunded[views[i].ID]
	}
	return views, nil
}

func checkLimit(limit int) error {
	var v apperr.ValidationError
	if limit < 1 || limit > MaxPageSize {
		v.Add("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
	}
	return v.Err()
}

func encodeCursor(t Transfer) string {
	b := binary.BigEndian.AppendUint64(nil, uint64(t.CreatedAt.UnixMicro()))
	return base64.RawURLEncoding.EncodeToString(append(b, t.ID[:]...))
}

func decodeCursor(cursor string) (time.Time, uuid.UUID, error) {
	if cursor == "" {
		return time.Now().Add(time.Hour), uuid.Max, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	const timeSize = 8
	if len(b) != timeSize+len(uuid.UUID{}) {
		return time.Time{}, uuid.Nil, errors.New("invalid cursor")
	}
	micros := binary.BigEndian.Uint64(b)
	if micros > uint64(time.Now().Add(time.Hour).UnixMicro()) {
		return time.Time{}, uuid.Nil, errors.New("invalid cursor")
	}
	return time.UnixMicro(int64(micros)), uuid.UUID(b[timeSize:]), nil
}
