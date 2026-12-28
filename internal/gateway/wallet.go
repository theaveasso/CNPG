package gateway

import (
	"context"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	walletv1 "github.com/theaveasso/cnpg/gen/wallet/v1"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/wallet/walletclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type (
	money struct {
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	createWalletRequest struct {
		Currency string `json:"currency"`
	}
	depositRequest struct {
		money
	}
	walletResponse struct {
		ID        string    `json:"id"`
		OwnerID   string    `json:"owner_id"`
		Currency  string    `json:"currency"`
		CreatedAt time.Time `json:"created_at"`
	}
	balanceResponse struct {
		WalletID string `json:"wallet_id"`
		Balance  money  `json:"balance"`
	}
	entryResponse struct {
		ID            int64     `json:"id"`
		TransactionID string    `json:"transaction_id"`
		Description   string    `json:"description"`
		Direction     string    `json:"direction"`
		Amount        money     `json:"amount"`
		CreatedAt     time.Time `json:"created_at"`
	}
	entriesResponse struct {
		Entries    []entryResponse `json:"entries"`
		NextCursor string          `json:"next_cursor,omitempty"`
	}
	depositResponse struct {
		TransactionID string    `json:"transaction_id"`
		WalletID      string    `json:"wallet_id"`
		Amount        money     `json:"amount"`
		CreatedAt     time.Time `json:"created_at"`
	}
)

var directions = map[walletv1.EntryDirection]string{
	walletv1.EntryDirection_ENTRY_DIRECTION_DEBIT:  "debit",
	walletv1.EntryDirection_ENTRY_DIRECTION_CREDIT: "credit",
}

type walletHandler struct {
	client *walletclient.Client
}

func (h *walletHandler) createWallet(w http.ResponseWriter, r *http.Request) error {
	var req createWalletRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	resp, err := h.client.CreateWallet(withCallerToken(r), &walletv1.CreateWalletRequest{Currency: req.Currency})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusCreated, toWallet(resp.GetWallet()))
	return nil
}

func (h *walletHandler) getWallet(w http.ResponseWriter, r *http.Request) error {
	resp, err := h.client.GetWallet(withCallerToken(r), &walletv1.GetWalletRequest{WalletId: r.PathValue("id")})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusOK, toWallet(resp.GetWallet()))
	return nil
}

func (h *walletHandler) getBalance(w http.ResponseWriter, r *http.Request) error {
	resp, err := h.client.GetBalance(withCallerToken(r), &walletv1.GetBalanceRequest{WalletId: r.PathValue("id")})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusOK, balanceResponse{WalletID: resp.GetWalletId(), Balance: fromProtoMoney(resp.GetBalance())})
	return nil
}

func (h *walletHandler) listEntries(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.QueryInt(r, "limit", 0)
	if err != nil {
		return err
	}

	resp, err := h.client.ListEntries(withCallerToken(r), &walletv1.ListEntriesRequest{
		WalletId: r.PathValue("id"),
		Cursor:   r.URL.Query().Get("cursor"),
		Limit:    int64(limit),
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusOK, toEntries(resp))
	return nil
}

func (h *walletHandler) deposit(w http.ResponseWriter, r *http.Request) error {
	var req depositRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	var header metadata.MD
	resp, err := h.client.Deposit(withCallerToken(r), &walletv1.DepositRequest{
		IdempotencyKey: r.Header.Get(idempotency.KeyHeader),
		WalletId:       r.PathValue("id"),
		Amount:         toProtoMoney(req.money)},
		grpc.Header(&header))
	if err != nil {
		return err
	}
	copyReplayed(w, header)

	httpx.WriteJSON(w, r, http.StatusCreated, depositResponse{
		TransactionID: resp.GetTransactionId(),
		WalletID:      resp.GetWalletId(),
		Amount:        fromProtoMoney(resp.GetAmount()),
		CreatedAt:     resp.GetCreateTime().AsTime(),
	})
	return nil
}

func rpc(fn httpx.HandlerFunc) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if err := checkText(r); err != nil {
			return err
		}
		return fromRPC(fn(w, r))
	}
}

// checkText refuses what a gRPC message can't carry. The strings in a JSON body are always UTF-8.
func checkText(r *http.Request) error {
	if !utf8.ValidString(r.Header.Get(idempotency.KeyHeader)) {
		return errBadKey
	}
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	if !utf8.ValidString(r.URL.Path) || !utf8.ValidString(query) {
		return errNotUTF8
	}
	return nil
}

func withCallerToken(r *http.Request) context.Context {
	return metadata.AppendToOutgoingContext(r.Context(), "authorization", r.Header.Get("Authorization"))
}

func copyReplayed(w http.ResponseWriter, header metadata.MD) {
	if v := header.Get(idempotency.ReplayedHeader); len(v) > 0 {
		w.Header().Set(idempotency.ReplayedHeader, v[0])
	}
}

func toWallet(w *walletv1.Wallet) walletResponse {
	return walletResponse{
		ID:        w.GetId(),
		OwnerID:   w.GetOwnerId(),
		Currency:  w.GetCurrency(),
		CreatedAt: w.GetCreateTime().AsTime(),
	}
}

func toEntries(resp *walletv1.ListEntriesResponse) entriesResponse {
	out := entriesResponse{
		Entries:    make([]entryResponse, len(resp.GetEntries())),
		NextCursor: resp.GetNextCursor(),
	}
	for i, e := range resp.GetEntries() {
		out.Entries[i] = entryResponse{
			ID:            e.GetId(),
			TransactionID: e.GetTransactionId(),
			Description:   e.GetDescription(),
			Direction:     directions[e.GetDirection()],
			Amount:        fromProtoMoney(e.GetAmount()),
			CreatedAt:     e.GetCreateTime().AsTime(),
		}
	}
	return out
}

func toProtoMoney(m money) *walletv1.Money {
	return &walletv1.Money{AmountMinor: m.Amount, Currency: m.Currency}
}

func fromProtoMoney(m *walletv1.Money) money {
	return money{Amount: m.GetAmountMinor(), Currency: m.GetCurrency()}
}
