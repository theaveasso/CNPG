package gateway

import (
	"net/http"
	"time"

	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type (
	quoteRequest struct {
		From       string `json:"from"`
		To         string `json:"to"`
		SellAmount int64  `json:"sell_amount"`
		BuyAmount  int64  `json:"buy_amount"`
	}
	convertRequest struct {
		QuoteID string `json:"quote_id"`
	}
	rateResponse struct {
		Pair     string    `json:"pair"`
		Mid      string    `json:"mid"`
		Customer string    `json:"customer"`
		Source   string    `json:"source"`
		AsOf     time.Time `json:"as_of"`
	}
	quoteResponse struct {
		ID            string       `json:"id"`
		Status        string       `json:"status"`
		From          string       `json:"from"`
		To            string       `json:"to"`
		Sell          money        `json:"sell"`
		Buy           money        `json:"buy"`
		Fee           money        `json:"fee"`
		Total         money        `json:"total"`
		Spread        money        `json:"spread"`
		Rate          rateResponse `json:"rate"`
		CreatedAt     time.Time    `json:"created_at"`
		ExpiresAt     time.Time    `json:"expires_at"`
		TransactionID string       `json:"transaction_id,omitempty"`
	}
)

var quoteStatuses = map[walletv1.QuoteStatus]string{
	walletv1.QuoteStatus_QUOTE_STATUS_OPEN:    "open",
	walletv1.QuoteStatus_QUOTE_STATUS_USED:    "used",
	walletv1.QuoteStatus_QUOTE_STATUS_EXPIRED: "expired",
}

type fxHandler struct {
	client *walletclient.Client
}

func (h *fxHandler) quote(w http.ResponseWriter, r *http.Request) error {
	var req quoteRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	resp, err := h.client.CreateQuote(withCallerToken(r), &walletv1.CreateQuoteRequest{
		FromWalletId:    req.From,
		ToWalletId:      req.To,
		SellAmountMinor: req.SellAmount,
		BuyAmountMinor:  req.BuyAmount,
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusCreated, toQuote(resp.GetQuote()))
	return nil
}

func (h *fxHandler) getQuote(w http.ResponseWriter, r *http.Request) error {
	resp, err := h.client.GetQuote(withCallerToken(r), &walletv1.GetQuoteRequest{QuoteId: r.PathValue("id")})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toQuote(resp.GetQuote()))
	return nil
}

func (h *fxHandler) convert(w http.ResponseWriter, r *http.Request) error {
	var req convertRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var header metadata.MD
	resp, err := h.client.ConvertQuote(withCallerToken(r), &walletv1.ConvertQuoteRequest{
		IdempotencyKey: r.Header.Get(idempotency.KeyHeader),
		QuoteId:        req.QuoteID,
	}, grpc.Header(&header))
	if err != nil {
		return err
	}
	copyReplayed(w, header)
	httpx.WriteJSON(w, r, http.StatusCreated, toQuote(resp.GetQuote()))
	return nil
}

func toQuote(q *walletv1.Quote) quoteResponse {
	rate := q.GetRate()
	return quoteResponse{
		ID:     q.GetId(),
		Status: quoteStatuses[q.GetStatus()],
		From:   q.GetFromWalletId(),
		To:     q.GetToWalletId(),
		Sell:   fromProtoMoney(q.GetSell()),
		Buy:    fromProtoMoney(q.GetBuy()),
		Fee:    fromProtoMoney(q.GetFee()),
		Total:  fromProtoMoney(q.GetTotal()),
		Spread: fromProtoMoney(q.GetSpread()),
		Rate: rateResponse{
			Pair:     rate.GetBase() + "/" + rate.GetQuote(),
			Mid:      rate.GetMid(),
			Customer: rate.GetCustomer(),
			Source:   rate.GetSource(),
			AsOf:     rate.GetAsOfTime().AsTime(),
		},
		CreatedAt:     q.GetCreateTime().AsTime(),
		ExpiresAt:     q.GetExpireTime().AsTime(),
		TransactionID: q.GetTransactionId(),
	}
}
