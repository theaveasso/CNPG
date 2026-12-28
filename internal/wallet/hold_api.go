package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *Store) Hold(ctx context.Context, id uuid.UUID) (Hold, error) {
	h, err := s.q.GetHoldByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hold{}, ErrHoldNotFound
	}
	if err != nil {
		return Hold{}, fmt.Errorf("hold %s: %w", id, err)
	}
	return h, err
}

func (s *Service) PlaceHold(ctx context.Context, holdID, walletID string, amount Money, ttlSeconds int64) (Hold, error) {
	var v apperr.ValidationError
	id := checkUUID("hold_id", holdID, &v)
	checkAmount(amount, &v)
	checkCurrency(amount.Currency, &v)
	if ttlSeconds < 0 || ttlSeconds > MaxHoldTTLSeconds {
		v.Add("ttl_seconds", fmt.Sprintf("must be between 0 and %d", MaxHoldTTLSeconds))
	}
	w, err := s.walletField(ctx, "wallet_id", walletID, &v)
	if err != nil {
		return Hold{}, err
	}
	if w.ID != uuid.Nil && amount.Currency != w.Currency {
		v.Add("currency", "must match the wallet's currency, "+w.Currency)
	}
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	return s.store.PlaceHold(ctx, id, w, amount, ttlSeconds)
}

func (s *Service) CaptureHold(ctx context.Context, holdID, toID string) (Hold, error) {
	h, err := s.hold(ctx, holdID)
	if err != nil {
		return Hold{}, err
	}
	var v apperr.ValidationError
	to, err := s.anyone().walletField(ctx, "to_wallet_id", toID, &v)
	if err != nil {
		return Hold{}, err
	}
	if to.ID != uuid.Nil {
		switch {
		case to.ID == h.WalletID:
			v.Add("to_wallet_id", "must be a different wallet")
		case to.Currency != h.Currency:
			v.Add("to_wallet_id", "must be a "+h.Currency+" wallet, like the hold")
		}
	}
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	return s.store.CaptureHold(ctx, h.ID, to)
}

func (s *Service) ReleaseHold(ctx context.Context, holdID string) (Hold, error) {
	h, err := s.hold(ctx, holdID)
	if err != nil {
		return Hold{}, err
	}
	return s.store.ReleaseHold(ctx, h.ID)
}

func (s *Service) hold(ctx context.Context, holdID string) (Hold, error) {
	var v apperr.ValidationError
	id := checkUUID("hold_id", holdID, &v)
	if err := v.Err(); err != nil {
		return Hold{}, err
	}
	h, err := s.store.Hold(ctx, id)
	if err != nil {
		return Hold{}, err
	}
	_, err = s.wallet(ctx, h.WalletID)
	if errors.Is(err, ErrWalletNotFound) {
		return Hold{}, ErrHoldNotFound
	}
	return h, err
}

func (s *GRPCServer) PlaceHold(ctx context.Context, req *walletv1.PlaceHoldRequest) (*walletv1.PlaceHoldResponse, error) {
	h, err := s.svc.As(caller(ctx)).PlaceHold(ctx, req.GetHoldId(), req.GetWalletId(), fromProtoMoney(req.GetAmount()), req.GetTtlSeconds())
	if err != nil {
		return nil, err
	}
	return &walletv1.PlaceHoldResponse{Hold: toProtoHold(h)}, nil
}

func (s *GRPCServer) CaptureHold(ctx context.Context, req *walletv1.CaptureHoldRequest) (*walletv1.CaptureHoldResponse, error) {
	h, err := s.svc.As(caller(ctx)).CaptureHold(ctx, req.GetHoldId(), req.GetToWalletId())
	if err != nil {
		return nil, err
	}
	return &walletv1.CaptureHoldResponse{Hold: toProtoHold(h)}, nil
}

func (s *GRPCServer) ReleaseHold(ctx context.Context, req *walletv1.ReleaseHoldRequest) (*walletv1.ReleaseHoldResponse, error) {
	h, err := s.svc.As(caller(ctx)).ReleaseHold(ctx, req.GetHoldId())
	if err != nil {
		return nil, err
	}
	return &walletv1.ReleaseHoldResponse{Hold: toProtoHold(h)}, nil
}

func toProtoHold(h Hold) *walletv1.Hold {
	out := &walletv1.Hold{
		Id:         h.ID.String(),
		WalletId:   h.WalletID.String(),
		Amount:     toProtoMoney(Money{Amount: h.Amount, Currency: h.Currency}),
		Status:     toProtoHoldStatus(h.Status),
		CreateTime: timestamppb.New(h.CreatedAt),
	}
	if h.ExpiresAt.Valid {
		out.ExpireTime = timestamppb.New(h.ExpiresAt.Time)
	}
	return out
}

func toProtoHoldStatus(s HoldStatus) walletv1.HoldStatus {
	switch s {
	case HoldStatusHeld:
		return walletv1.HoldStatus_HOLD_STATUS_HELD
	case HoldStatusCaptured:
		return walletv1.HoldStatus_HOLD_STATUS_CAPTURED
	case HoldStatusReleased:
		return walletv1.HoldStatus_HOLD_STATUS_RELEASED
	default:
		return walletv1.HoldStatus_HOLD_STATUS_UNSPECIFIED
	}
}
