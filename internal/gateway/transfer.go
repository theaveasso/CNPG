package gateway

import (
	"net/http"
	"time"

	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/transfer/transferclient"
)

type (
	transferRequest struct {
		money
		From string `json:"from"`
		To   string `json:"to"`
	}
	refundRequest struct {
		Amount *int64 `json:"amount"`
	}
	transferResponse struct {
		ID          string    `json:"id"`
		Status      string    `json:"status"`
		From        string    `json:"from"`
		To          string    `json:"to"`
		Amount      money     `json:"amount"`
		Refunded    int64     `json:"refunded,omitempty"`
		RefundOf    string    `json:"refund_of,omitempty"`
		FailureCode string    `json:"failure_code,omitempty"`
		CreatedAt   time.Time `json:"created_at"`
	}
	transfersResponse struct {
		Transfers  []transferResponse `json:"transfers"`
		NextCursor string             `json:"next_cursor,omitempty"`
	}
	limitsResponse struct {
		Transfers countLimit  `json:"transfers"`
		Amount    amountLimit `json:"amount"`
	}
	countLimit struct {
		Limit         int64 `json:"limit"`
		Used          int64 `json:"used"`
		Left          int64 `json:"left"`
		WindowSeconds int64 `json:"window_seconds"`
	}
	amountLimit struct {
		countLimit
		Currency string `json:"currency"`
	}
)

var transferStatuses = map[transferv1.TransferStatus]string{
	transferv1.TransferStatus_TRANSFER_STATUS_PENDING:   "pending",
	transferv1.TransferStatus_TRANSFER_STATUS_IN_REVIEW: "in_review",
	transferv1.TransferStatus_TRANSFER_STATUS_HELD:      "held",
	transferv1.TransferStatus_TRANSFER_STATUS_RELEASING: "releasing",
	transferv1.TransferStatus_TRANSFER_STATUS_COMPLETED: "completed",
	transferv1.TransferStatus_TRANSFER_STATUS_FAILED:    "failed",
}

var transferDirections = map[string]transferv1.TransferDirection{
	"":         transferv1.TransferDirection_TRANSFER_DIRECTION_SENT,
	"sent":     transferv1.TransferDirection_TRANSFER_DIRECTION_SENT,
	"received": transferv1.TransferDirection_TRANSFER_DIRECTION_RECEIVED,
}

type transferHandler struct {
	client *transferclient.Client
}

func (h *transferHandler) create(w http.ResponseWriter, r *http.Request) error {
	var req transferRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	resp, err := h.client.CreateTransfer(withCallerToken(r), &transferv1.CreateTransferRequest{
		IdempotencyKey: r.Header.Get(idempotency.KeyHeader),
		FromWalletId:   req.From,
		ToWalletId:     req.To,
		Amount:         &transferv1.Money{AmountMinor: req.Amount, Currency: req.Currency},
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, createdStatus(resp.GetTransfer()), toTransfer(resp.GetTransfer()))
	return nil
}

func (h *transferHandler) refund(w http.ResponseWriter, r *http.Request) error {
	var req refundRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	resp, err := h.client.RefundTransfer(withCallerToken(r), &transferv1.RefundTransferRequest{
		IdempotencyKey: r.Header.Get(idempotency.KeyHeader),
		TransferId:     r.PathValue("id"),
		AmountMinor:    req.Amount,
	})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, createdStatus(resp.GetTransfer()), toTransfer(resp.GetTransfer()))
	return nil
}

func (h *transferHandler) get(w http.ResponseWriter, r *http.Request) error {
	resp, err := h.client.GetTransfer(withCallerToken(r), &transferv1.GetTransferRequest{Id: r.PathValue("id")})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusOK, toTransfer(resp.GetTransfer()))
	return nil
}

func (h *transferHandler) list(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.QueryInt(r, "limit", 0)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	var v apperr.ValidationError
	direction, ok := transferDirections[query.Get("direction")]
	if !ok {
		v.Add("direction", "must be sent or received")
	}
	status, ok := transferStatus(query.Get("status"))
	if !ok {
		v.Add("status", "must be pending, in_review, held, releasing, completed or failed")
	}
	if err := v.Err(); err != nil {
		return err
	}

	resp, err := h.client.ListTransfers(withCallerToken(r), &transferv1.ListTransfersRequest{
		Direction: direction,
		Status:    status,
		Cursor:    query.Get("cursor"),
		Limit:     int64(limit),
	})
	if err != nil {
		return err
	}

	out := transfersResponse{Transfers: make([]transferResponse, len(resp.GetTransfers())), NextCursor: resp.GetNextCursor()}
	for i, t := range resp.GetTransfers() {
		out.Transfers[i] = toTransfer(t)
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h *transferHandler) limits(w http.ResponseWriter, r *http.Request) error {
	l, err := h.client.GetLimits(withCallerToken(r), &transferv1.GetLimitsRequest{})
	if err != nil {
		return err
	}

	httpx.WriteJSON(w, r, http.StatusOK, limitsResponse{
		Transfers: toLimit(l.GetMaxTransfers(), l.GetUsedTransfers(), l.GetTransferWindowSeconds()),
		Amount: amountLimit{
			countLimit: toLimit(l.GetMaxAmount().GetAmountMinor(), l.GetUsedAmount().GetAmountMinor(), l.GetAmountWindowSeconds()),
			Currency:   l.GetMaxAmount().GetCurrency(),
		},
	})
	return nil
}

func toLimit(limit, used, window int64) countLimit {
	return countLimit{Limit: limit, Used: used, Left: max(0, limit-used), WindowSeconds: window}
}

// createdStatus is 202 while a person still has to approve the transfer.
func createdStatus(t *transferv1.Transfer) int {
	if t.GetStatus() == transferv1.TransferStatus_TRANSFER_STATUS_IN_REVIEW {
		return http.StatusAccepted
	}
	return http.StatusCreated
}

func transferStatus(name string) (transferv1.TransferStatus, bool) {
	if name == "" {
		return transferv1.TransferStatus_TRANSFER_STATUS_UNSPECIFIED, true
	}
	for status, known := range transferStatuses {
		if known == name {
			return status, true
		}
	}
	return transferv1.TransferStatus_TRANSFER_STATUS_UNSPECIFIED, false
}

func toTransfer(t *transferv1.Transfer) transferResponse {
	return transferResponse{
		ID:          t.GetId(),
		Status:      transferStatuses[t.GetStatus()],
		From:        t.GetFromWalletId(),
		To:          t.GetToWalletId(),
		Amount:      money{Amount: t.GetAmount().GetAmountMinor(), Currency: t.GetAmount().GetCurrency()},
		Refunded:    t.GetRefundedMinor(),
		RefundOf:    t.GetRefundOf(),
		FailureCode: t.GetFailureCode(),
		CreatedAt:   t.GetCreateTime().AsTime(),
	}
}
