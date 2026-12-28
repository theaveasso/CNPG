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
	t, err := s.svc.Create(authn.ForwardToken(ctx), user, req.GetIdempotencyKey(), Request{
		From:     req.GetFromWalletId(),
		To:       req.GetToWalletId(),
		Amount:   req.GetAmount().GetAmountMinor(),
		Currency: req.GetAmount().GetCurrency(),
	})
	if err != nil {
		return nil, err
	}
	if t.Status == StatusFailed {
		return nil, apperr.NewRule(t.FailureCode, failureMessage(t.FailureCode))
	}
	return &transferv1.CreateTransferResponse{Transfer: toProto(t)}, nil
}

func failureMessage(code string) string {
	if code == "insufficient_funds" {
		return "insufficient funds"
	}
	return "the wallet refused this transfer, check both wallets and the currency"
}

func toProto(t Transfer) *transferv1.Transfer {
	return &transferv1.Transfer{
		Id:           t.ID.String(),
		FromWalletId: t.FromWalletID.String(),
		ToWalletId:   t.ToWalletID.String(),
		Amount:       &transferv1.Money{AmountMinor: t.Amount, Currency: t.Currency},
		Status:       toProtoStatus(t.Status),
		CreateTime:   timestamppb.New(t.CreatedAt),
	}
}

func toProtoStatus(s Status) transferv1.TransferStatus {
	switch s {
	case StatusPending:
		return transferv1.TransferStatus_TRANSFER_STATUS_PENDING
	case StatusHeld:
		return transferv1.TransferStatus_TRANSFER_STATUS_HELD
	case StatusCompleted:
		return transferv1.TransferStatus_TRANSFER_STATUS_COMPLETED
	case StatusFailed:
		return transferv1.TransferStatus_TRANSFER_STATUS_FAILED
	default:
		return transferv1.TransferStatus_TRANSFER_STATUS_UNSPECIFIED
	}
}
