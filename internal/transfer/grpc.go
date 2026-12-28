package transfer

import (
	"context"

	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type GRPCServer struct {
	transferv1.UnimplementedTransferServiceServer
	svc *Service
}

func NewGRPCServer(svc *Service) *GRPCServer {
	return &GRPCServer{svc: svc}
}

func (s *GRPCServer) CreateTransfer(ctx context.Context, req *transferv1.CreateTransferRequest) (*transferv1.CreateTransferResponse, error) {
	user, ok := authn.UserID(ctx)
	if !ok {
		return nil, authn.ErrMissingToken
	}
	t, err := s.svc.Create(ctx, user, req.GetIdempotencyKey(), Request{
		From:     req.GetFromWalletId(),
		To:       req.GetToWalletId(),
		Amount:   req.GetAmount().GetAmountMinor(),
		Currency: req.GetAmount().GetCurrency(),
	})
	if err != nil {
		return nil, err
	}
	if err := failure(t); err != nil {
		return nil, err
	}
	return &transferv1.CreateTransferResponse{Transfer: toProto(View{Transfer: t})}, nil
}

func (s *GRPCServer) RefundTransfer(ctx context.Context, req *transferv1.RefundTransferRequest) (*transferv1.RefundTransferResponse, error) {
	user, ok := authn.UserID(ctx)
	if !ok {
		return nil, authn.ErrMissingToken
	}
	t, err := s.svc.Refund(ctx, user, req.GetIdempotencyKey(), req.GetTransferId(), req.AmountMinor)
	if err != nil {
		return nil, err
	}
	if err := failure(t); err != nil {
		return nil, err
	}
	return &transferv1.RefundTransferResponse{Transfer: toProto(View{Transfer: t})}, nil
}

func (s *GRPCServer) GetTransfer(ctx context.Context, req *transferv1.GetTransferRequest) (*transferv1.GetTransferResponse, error) {
	user, ok := authn.UserID(ctx)
	if !ok {
		return nil, authn.ErrMissingToken
	}
	t, err := s.svc.Get(ctx, user, req.GetId())
	if err != nil {
		return nil, err
	}
	return &transferv1.GetTransferResponse{Transfer: toProto(t)}, nil
}

func (s *GRPCServer) ListTransfers(ctx context.Context, req *transferv1.ListTransfersRequest) (*transferv1.ListTransfersResponse, error) {
	user, ok := authn.UserID(ctx)
	if !ok {
		return nil, authn.ErrMissingToken
	}
	limit := int(req.GetLimit())
	if limit == 0 {
		limit = DefaultPageSize
	}
	page, err := s.svc.List(ctx, user, ListRequest{
		Received: req.GetDirection() == transferv1.TransferDirection_TRANSFER_DIRECTION_RECEIVED,
		Status:   fromProtoStatus(req.GetStatus()),
		Cursor:   req.GetCursor(),
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	out := &transferv1.ListTransfersResponse{Transfers: make([]*transferv1.Transfer, len(page.Transfers)), NextCursor: page.NextCursor}
	for i, t := range page.Transfers {
		out.Transfers[i] = toProto(t)
	}
	return out, nil
}

func (s *GRPCServer) GetLimits(ctx context.Context, _ *transferv1.GetLimitsRequest) (*transferv1.GetLimitsResponse, error) {
	user, ok := authn.UserID(ctx)
	if !ok {
		return nil, authn.ErrMissingToken
	}
	u, err := s.svc.Usage(ctx, user)
	if err != nil {
		return nil, err
	}
	return &transferv1.GetLimitsResponse{
		MaxTransfers:          int64(u.Limits.MaxCount),
		UsedTransfers:         int64(u.Recent.Count),
		TransferWindowSeconds: int64(u.Limits.CountWindow.Seconds()),
		MaxAmount:             &transferv1.Money{AmountMinor: u.Limits.MaxAmount, Currency: "USD"},
		UsedAmount:            &transferv1.Money{AmountMinor: u.Recent.Amount, Currency: "USD"},
		AmountWindowSeconds:   int64(u.Limits.AmountWindow.Seconds()),
	}, nil
}

func failure(t Transfer) error {
	if t.Status != StatusFailed {
		return nil
	}
	return apperr.NewRule(t.FailureCode, failureMessage(t.FailureCode))
}

func failureMessage(code string) string {
	switch code {
	case "insufficient_funds":
		return "insufficient funds"
	case codeRiskDeclined:
		return "this transfer was declined, too many in a short time: see /v1/limits"
	case codeReviewRejected:
		return "this transfer was reviewed and declined, the money is back in your wallet"
	case codeReviewExpired:
		return "nobody reviewed this transfer in time, the money is back in your wallet"
	}
	return "the wallet refused this transfer, check both wallets and the currency"
}

func toProto(t View) *transferv1.Transfer {
	out := &transferv1.Transfer{
		Id:           t.ID.String(),
		FromWalletId: t.FromWalletID.String(),
		ToWalletId:   t.ToWalletID.String(),
		Amount:       &transferv1.Money{AmountMinor: t.Amount, Currency: t.Currency},
		Status:       toProtoStatus(t.Status),
		CreateTime:   timestamppb.New(t.CreatedAt),

		FailureCode:   t.FailureCode,
		RefundedMinor: t.Refunded,
	}
	if t.RefundOf != nil {
		out.RefundOf = t.RefundOf.String()
	}
	return out
}

var protoStatuses = map[Status]transferv1.TransferStatus{
	StatusPending:   transferv1.TransferStatus_TRANSFER_STATUS_PENDING,
	StatusInReview:  transferv1.TransferStatus_TRANSFER_STATUS_IN_REVIEW,
	StatusHeld:      transferv1.TransferStatus_TRANSFER_STATUS_HELD,
	StatusReleasing: transferv1.TransferStatus_TRANSFER_STATUS_RELEASING,
	StatusCompleted: transferv1.TransferStatus_TRANSFER_STATUS_COMPLETED,
	StatusFailed:    transferv1.TransferStatus_TRANSFER_STATUS_FAILED,
}

func toProtoStatus(s Status) transferv1.TransferStatus {
	return protoStatuses[s]
}

func fromProtoStatus(p transferv1.TransferStatus) Status {
	for s, known := range protoStatuses {
		if known == p {
			return s
		}
	}
	return ""
}
