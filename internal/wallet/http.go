package wallet

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
)

type Handler struct {
	svc  *Service
	keys *idempotency.Store
}

func NewHandler(svc *Service, keys *idempotency.Store) *Handler {
	return &Handler{svc: svc, keys: keys}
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
		Currency string `json:"currency"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	return h.idempotent(w, r, req, func(svc *Service) (idempotency.Response, error) {
		acc, err := svc.CreateWallet(r.Context(), caller(r.Context()).String(), req.Currency)
		if err != nil {
			return idempotency.Response{}, err
		}
		return idempotency.NewResponse(http.StatusCreated, walletResponse{
			ID:        acc.ID,
			OwnerID:   acc.OwnerID,
			Currency:  acc.Currency,
			CreatedAt: acc.CreatedAt,
		})
	})
}

func (h *Handler) getWallet(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.as(r).Wallet(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toWallet(acc))
	return nil
}

func (h *Handler) getBalance(w http.ResponseWriter, r *http.Request) error {
	ab, err := h.as(r).Balance(r.Context(), r.PathValue("id"))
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

	return h.idempotent(w, r, amount, func(svc *Service) (idempotency.Response, error) {
		tx, err := svc.Deposit(r.Context(), ownerID, amount)
		if err != nil {
			return idempotency.Response{}, err
		}
		return idempotency.NewResponse(http.StatusCreated, toDeposit(ownerID, amount, tx))
	})
}

func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) error {
	walletID := r.PathValue("id")
	limit, err := httpx.QueryInt(r, "limit", DefaultPageSize)
	if err != nil {
		return err
	}

	page, err := h.as(r).ListEntries(r.Context(), walletID, r.URL.Query().Get("cursor"), limit)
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

	return h.idempotent(w, r, req, func(svc *Service) (idempotency.Response, error) {
		amount := Money{Amount: req.Amount, Currency: req.Currency}
		tr, err := svc.Transfer(r.Context(), req.From, req.To, amount)
		if err != nil {
			return idempotency.Response{}, err
		}
		return idempotency.NewResponse(http.StatusCreated, toTransferResponse(tr))
	})
}

func caller(ctx context.Context) uuid.UUID {
	uid, _ := authn.UserID(ctx)
	return uid
}

func (h *Handler) as(r *http.Request) *Service {
	return h.svc.As(caller(r.Context()))
}

func (h *Handler) idempotent(w http.ResponseWriter, r *http.Request, req any, do func(svc *Service) (idempotency.Response, error)) error {
	key, err := idempotency.NewKey(r, caller(r.Context()).String(), req)
	if err != nil {
		return err
	}

	resp, err := h.keys.Run(r.Context(), key, func(tx pgx.Tx) (idempotency.Response, error) {
		return do(h.as(r).WithTx(tx))
	})
	if err != nil {
		return err
	}
	resp.Write(w)
	return nil
}
