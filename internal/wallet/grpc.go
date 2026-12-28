package wallet

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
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

func (s *GRPCServer) ListEntries(ctx context.Context, req *walletv1.ListEntriesRequest) (*walletv1.ListEntriesResponse, error) {
	limit := int(req.GetLimit())
	if limit == 0 {
		limit = DefaultPageSize
	}
	page, err := s.svc.As(caller(ctx)).ListEntries(ctx, req.GetWalletId(), req.GetCursor(), limit)
	if err != nil {
		return nil, err
	}
	return toProtoEntries(page), nil
}

func (s *GRPCServer) Deposit(ctx context.Context, req *walletv1.DepositRequest) (*walletv1.DepositResponse, error) {
	resp := &walletv1.DepositResponse{}
	err := s.once(ctx, req, resp, func(svc *Service) (proto.Message, error) {
		d, err := svc.Deposit(ctx, req.GetWalletId(), fromProtoMoney(req.GetAmount()))
		if err != nil {
			return nil, err
		}
		return toProtoDeposit(d, req.GetWalletId(), fromProtoMoney(req.GetAmount())), nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (s *GRPCServer) CreateQuote(ctx context.Context, req *walletv1.CreateQuoteRequest) (*walletv1.CreateQuoteResponse, error) {
	q, err := s.svc.As(caller(ctx)).CreateQuote(ctx, QuoteRequest{
		From:       req.GetFromWalletId(),
		To:         req.GetToWalletId(),
		SellAmount: req.GetSellAmountMinor(),
		BuyAmount:  req.GetBuyAmountMinor(),
	})
	if err != nil {
		return nil, err
	}
	return &walletv1.CreateQuoteResponse{Quote: toProtoQuote(q)}, nil
}

func (s *GRPCServer) GetQuote(ctx context.Context, req *walletv1.GetQuoteRequest) (*walletv1.GetQuoteResponse, error) {
	q, err := s.svc.As(caller(ctx)).Quote(ctx, req.GetQuoteId())
	if err != nil {
		return nil, err
	}
	return &walletv1.GetQuoteResponse{Quote: toProtoQuote(q)}, nil
}

func (s *GRPCServer) ConvertQuote(ctx context.Context, req *walletv1.ConvertQuoteRequest) (*walletv1.ConvertQuoteResponse, error) {
	resp := &walletv1.ConvertQuoteResponse{}
	err := s.once(ctx, req, resp, func(svc *Service) (proto.Message, error) {
		q, err := svc.Convert(ctx, req.GetQuoteId())
		if err != nil {
			return nil, err
		}
		return &walletv1.ConvertQuoteResponse{Quote: toProtoQuote(q)}, nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (s *GRPCServer) CreateWallet(ctx context.Context, req *walletv1.CreateWalletRequest) (*walletv1.CreateWalletResponse, error) {
	acc, err := s.svc.CreateWallet(ctx, caller(ctx).String(), req.GetCurrency())
	if err != nil {
		return nil, err
	}
	return &walletv1.CreateWalletResponse{Wallet: toProtoWallet(acc)}, nil
}

func (s *GRPCServer) PlaceHold(ctx context.Context, req *walletv1.PlaceHoldRequest) (*walletv1.PlaceHoldResponse, error) {
	h, err := s.svc.As(caller(ctx)).PlaceRefundHold(ctx, req.GetHoldId(), req.GetWalletId(), fromProtoMoney(req.GetAmount()), req.GetTtlSeconds(), req.GetRefundOfHoldId())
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

func (s *GRPCServer) DescribeWallet(ctx context.Context, req *walletv1.DescribeWalletRequest) (*walletv1.DescribeWalletResponse, error) {
	if !authn.IsService(ctx) {
		return nil, fmt.Errorf("%w: only a service can describe wallets", apperr.ErrForbidden)
	}
	acc, err := s.svc.Describe(ctx, req.GetWalletId())
	if err != nil {
		return nil, err
	}
	return &walletv1.DescribeWalletResponse{Wallet: toProtoWallet(acc)}, nil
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

func toProtoEntries(page EntryPage) *walletv1.ListEntriesResponse {
	out := &walletv1.ListEntriesResponse{
		Entries:    make([]*walletv1.Entry, len(page.Entries)),
		NextCursor: page.NextCursor,
	}
	for i, e := range page.Entries {
		out.Entries[i] = &walletv1.Entry{
			Id:            e.ID,
			TransactionId: e.TransactionID.String(),
			Direction:     toProtoDirection(e.Direction),
			Amount:        toProtoMoney(Money{Amount: e.Amount, Currency: e.Currency}),
			CreateTime:    timestamppb.New(e.CreatedAt),
			Description:   e.Description,
		}
	}
	return out
}

func toProtoDirection(d Direction) walletv1.EntryDirection {
	switch d {
	case Debit:
		return walletv1.EntryDirection_ENTRY_DIRECTION_DEBIT
	case Credit:
		return walletv1.EntryDirection_ENTRY_DIRECTION_CREDIT
	default:
		return walletv1.EntryDirection_ENTRY_DIRECTION_UNSPECIFIED
	}
}

func toProtoMoney(m Money) *walletv1.Money {
	return &walletv1.Money{
		AmountMinor: m.Amount,
		Currency:    m.Currency,
	}
}

func fromProtoMoney(m *walletv1.Money) Money {
	return Money{
		Amount:   m.GetAmountMinor(),
		Currency: m.GetCurrency(),
	}
}

func toProtoDeposit(d Transaction, wid string, amount Money) *walletv1.DepositResponse {
	return &walletv1.DepositResponse{
		TransactionId: d.Transaction.ID.String(),
		WalletId:      wid,
		Amount:        toProtoMoney(amount),
		CreateTime:    timestamppb.New(d.Transaction.CreatedAt),
	}
}

func toProtoQuote(q Quote) *walletv1.Quote {
	out := &walletv1.Quote{
		Id:           q.ID.String(),
		Status:       walletv1.QuoteStatus_QUOTE_STATUS_OPEN,
		FromWalletId: q.FromWalletID.String(),
		ToWalletId:   q.ToWalletID.String(),
		Sell:         toProtoMoney(Money{Amount: q.SellAmount, Currency: q.SellCurrency}),
		Buy:          toProtoMoney(Money{Amount: q.BuyAmount, Currency: q.BuyCurrency}),
		Fee:          toProtoMoney(Money{Amount: q.Fee, Currency: q.SellCurrency}),
		Total:        toProtoMoney(Money{Amount: q.SellAmount + q.Fee, Currency: q.SellCurrency}),
		Spread:       toProtoMoney(Money{Amount: q.Spread, Currency: q.BuyCurrency}),
		Rate: &walletv1.ExchangeRate{
			Base:     q.BaseCurrency,
			Quote:    quoteCurrency(q.FXQuote),
			Mid:      q.MidPrice.String(),
			Customer: q.Price.String(),
			Source:   q.RateSource,
			AsOfTime: timestamppb.New(q.RateAsOf),
		},
		CreateTime: timestamppb.New(q.CreatedAt),
		ExpireTime: timestamppb.New(q.ExpiresAt),
	}
	switch {
	case q.TransactionID != nil:
		out.Status = walletv1.QuoteStatus_QUOTE_STATUS_USED
		out.TransactionId = q.TransactionID.String()
	case q.Expired:
		out.Status = walletv1.QuoteStatus_QUOTE_STATUS_EXPIRED
	}
	return out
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

func requestKey(ctx context.Context, req keyedRequest) (idempotency.Key, error) {
	userID, ok := authn.UserID(ctx)
	if !ok {
		return idempotency.Key{}, authn.ErrMissingToken
	}
	method, _ := grpc.Method(ctx)
	return idempotency.BuildKey("grpc", method, userID.String(), req.GetIdempotencyKey(), req)
}

type keyedRequest interface {
	proto.Message
	GetIdempotencyKey() string
}

func (s *GRPCServer) once(ctx context.Context, req keyedRequest, resp proto.Message, do func(svc *Service) (proto.Message, error)) error {
	key, err := requestKey(ctx, req)
	if err != nil {
		return err
	}

	stored, err := s.keys.Run(ctx, key, func(tx pgx.Tx) (idempotency.Response, error) {
		out, err := do(s.svc.As(caller(ctx)).WithTx(tx))
		if err != nil {
			return idempotency.Response{}, err
		}
		body, err := proto.Marshal(out)
		if err != nil {
			return idempotency.Response{}, fmt.Errorf("encode response: %w", err)
		}
		return idempotency.Response{Status: int(codes.OK), Body: body}, nil
	})
	if err != nil {
		return err
	}

	if stored.Replayed {
		grpc.SetHeader(ctx, metadata.Pairs(idempotency.ReplayedHeader, "true"))
	}

	if err := proto.Unmarshal(stored.Body, resp); err != nil {
		return fmt.Errorf("decode stored response: %w", err)
	}
	return nil
}
