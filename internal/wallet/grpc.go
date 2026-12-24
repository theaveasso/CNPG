package wallet

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type GRPCServer struct {
	walletv1.UnimplementedWalletServiceServer
	svc  *Service
	keys *idempotency.Store
}

func NewGRPCServer(svc *Service, keys *idempotency.Store) *GRPCServer {
	return &GRPCServer{svc: svc, keys: keys}
}

func (s *GRPCServer) GetWallet(ctx context.Context, req *walletv1.GetWalletRequest) (*walletv1.GetWalletResponse, error) {
	acc, err := s.svc.As(caller(ctx)).Wallet(ctx, req.GetWalletId())
	if err != nil {
		return nil, err
	}
	return &walletv1.GetWalletResponse{Wallet: toProtoWallet(acc)}, nil
}

func (s *GRPCServer) GetBalance(ctx context.Context, req *walletv1.GetBalanceRequest) (*walletv1.GetBalanceResponse, error) {
	b, err := s.svc.As(caller(ctx)).Balance(ctx, req.GetWalletId())
	if err != nil {
		return nil, err
	}
	return &walletv1.GetBalanceResponse{
		WalletId: b.AccountID.String(),
		Balance:  toProtoMoney(Money{Amount: b.Balance, Currency: b.Currency})}, nil
}

func (s *GRPCServer) Transfer(ctx context.Context, req *walletv1.TransferRequest) (*walletv1.TransferResponse, error) {
	from, to := req.GetFromWalletId(), req.GetToWalletId()
	amount := Money{Amount: req.GetAmount().GetAmountMinor(), Currency: req.GetAmount().GetCurrency()}

	key, err := transferKey(ctx, req.GetIdempotencyKey(), from, to, amount)
	if err != nil {
		return nil, err
	}
	stored, err := s.keys.Run(ctx, key, func(tx pgx.Tx) (idempotency.Response, error) {
		tr, err := s.svc.As(caller(ctx)).WithTx(tx).Transfer(ctx, from, to, amount)
		if err != nil {
			return idempotency.Response{}, err
		}
		body, err := proto.Marshal(toTransfer(tr))
		if err != nil {
			return idempotency.Response{}, fmt.Errorf("encode response: %w", err)
		}
		return idempotency.Response{Status: int(codes.OK), Body: body}, nil
	})
	if err != nil {
		return nil, err
	}

	if stored.Replayed {
		grpc.SetHeader(ctx, metadata.Pairs(idempotency.ReplayedHeader, "true"))
	}
	resp := &walletv1.TransferResponse{}
	if err := proto.Unmarshal(stored.Body, resp); err != nil {
		return nil, fmt.Errorf("decode stored response: %w", err)
	}
	return resp, nil
}

func toProtoWallet(acc Account) *walletv1.Wallet {
	w := &walletv1.Wallet{
		Id:         acc.ID.String(),
		Currency:   acc.Currency,
		CreateTime: timestamppb.New(acc.CreatedAt),
	}
	if acc.OwnerID != nil {
		w.OwnerId = acc.OwnerID.String()
	}
	return w
}

func toProtoMoney(m Money) *walletv1.Money {
	return &walletv1.Money{
		AmountMinor: m.Amount,
		Currency:    m.Currency,
	}
}

func toTransfer(t Transfer) *walletv1.TransferResponse {
	return &walletv1.TransferResponse{
		TransactionId: t.TransactionID.String(),
		FromWalletId:  t.From.String(),
		ToWalletId:    t.To.String(),
		Amount:        toProtoMoney(t.Amount),
		CreateTime:    timestamppb.New(t.CreatedAt),
	}
}

func transferKey(ctx context.Context, value, from, to string, amount Money) (idempotency.Key, error) {
	userID, ok := authn.UserID(ctx)
	if !ok {
		return idempotency.Key{}, authn.ErrMissingToken
	}
	req := struct {
		From   string
		To     string
		Amount Money
	}{from, to, amount}
	return idempotency.BuildKey("grpc", walletv1.WalletService_Transfer_FullMethodName, userID.String(), value, req)
}
