package wallet

import (
	"context"
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
)

const (
	statementTimeout = time.Minute
	// Each download keeps a database connection until its last line is sent. A few slow
	// ones must not use up the pool that payments need.
	maxStatements = 3
)

var errStatementsBusy = httpx.NewError(http.StatusServiceUnavailable, "busy", "too many statements are being downloaded, try again in a minute")

type Handler struct {
	svc        *Service
	keys       *idempotency.Store
	statements chan struct{} // one place for each download that can run
}

func NewHandler(svc *Service, keys *idempotency.Store) *Handler {
	return &Handler{svc: svc, keys: keys, statements: make(chan struct{}, maxStatements)}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("POST /v1/wallets", httpx.HandlerFunc(h.createWallet))
	mux.Handle("GET  /v1/wallets/{id}", httpx.HandlerFunc(h.getWallet))
	mux.Handle("GET  /v1/wallets/{id}/balance", httpx.HandlerFunc(h.getBalance))
	mux.Handle("POST /v1/wallets/{id}/deposits", httpx.HandlerFunc(h.deposit))
	mux.Handle("GET  /v1/wallets/{id}/entries", httpx.HandlerFunc(h.listEntries))
	mux.Handle("GET  /v1/wallets/{id}/statement.csv", httpx.HandlerFunc(h.statement))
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

// statement sends lines as they are read. An error before the first one is a normal error
// answer; after it, the download is cut off, so nobody takes half a statement for a whole one.
func (h *Handler) statement(w http.ResponseWriter, r *http.Request) error {
	select {
	case h.statements <- struct{}{}:
		defer func() { <-h.statements }()
	default:
		w.Header().Set("Retry-After", "60")
		return errStatementsBusy
	}
	ctx, cancel := context.WithTimeout(r.Context(), statementTimeout)
	defer cancel()
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(statementTimeout)); err != nil {
		return fmt.Errorf("limit the download: %w", err)
	}

	from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
	lines, err := h.as(r).Statement(ctx, r.PathValue("id"), from, to)
	if err != nil {
		return err
	}
	var out *csv.Writer
	for line, err := range lines {
		if err != nil && out == nil {
			return err
		}
		if out == nil {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="statement-%s-to-%s.csv"`, from, to))
			w.Header().Set("Cache-Control", "no-store")
			out = csv.NewWriter(w)
			out.Write(statementColumns)
		}
		var rec []string
		if err == nil {
			rec, err = line.record()
		}
		if err == nil {
			err = out.Write(rec)
		}
		if err != nil {
			cutOff(r, err)
		}
	}
	if out.Flush(); out.Error() != nil {
		cutOff(r, out.Error())
	}
	return nil
}

func cutOff(r *http.Request, err error) {
	slog.WarnContext(r.Context(), "download cut off", "path", r.URL.Path, "err", err)
	panic(http.ErrAbortHandler)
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
