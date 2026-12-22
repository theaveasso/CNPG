package wallet

import (
	"net/http"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("POST /v1/wallets", httpx.HandlerFunc(h.createWallet))
	mux.Handle("GET  /v1/wallets/{id}", httpx.HandlerFunc(h.getWallet))
	mux.Handle("GET  /v1/wallets/{id}/balance", httpx.HandlerFunc(h.getBalance))
	mux.Handle("POST /v1/wallets/{id}/deposits", httpx.HandlerFunc(h.deposit))
	mux.Handle("GET  /v1/wallets/{id}/entries", httpx.HandlerFunc(h.listEntries))
	mux.Handle("POST /v1/transfers", httpx.HandlerFunc(h.transfer))
}

func (h *Handler) createWallet(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		OwnerID  string `json:"owner_id"`
		Currency string `json:"currency"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	acc, err := h.svc.CreateWallet(r.Context(), req.OwnerID, req.Currency)
	if err != nil {
		return err
	}

	w.Header().Set("Location", "/v1/wallets/"+acc.ID.String())
	httpx.WriteJSON(w, r, http.StatusCreated, toWallet(acc))
	return nil
}

func (h *Handler) getWallet(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.svc.Wallet(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toWallet(acc))
	return nil
}

func (h *Handler) getBalance(w http.ResponseWriter, r *http.Request) error {
	ab, err := h.svc.Balance(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toBalance(ab))
	return nil
}

func (h *Handler) deposit(w http.ResponseWriter, r *http.Request) error {
	ownerID := r.PathValue("id")
	var amount Money
	if err := httpx.DecodeJSON(w, r, &amount); err != nil {
		return err
	}

	tx, err := h.svc.Deposit(r.Context(), ownerID, amount)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusCreated, toDeposit(ownerID, amount, tx))
	return nil
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) error {
	walletID := r.PathValue("id")
	limit, err := httpx.QueryInt(r, "limit", DefaultPageSize)
	if err != nil {
		return err
	}

	page, err := h.svc.ListEntries(r.Context(), walletID, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toEntries(page))
	return nil
}

func (h *Handler) transfer(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	amount := Money{Amount: req.Amount, Currency: req.Currency}
	tr, err := h.svc.Transfer(r.Context(), req.From, req.To, amount)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusCreated, toTransferResponse(tr))

	return nil
}
