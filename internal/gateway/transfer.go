package gateway

import (
	"net/http"
	"time"

	transferv1 "github.com/theaveasso/cnpg/gen/transfer/v1"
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
	transferResponse struct {
		ID        string    `json:"id"`
		Status    string    `json:"status"`
		From      string    `json:"from"`
		To        string    `json:"to"`
		Amount    money     `json:"amount"`
		CreatedAt time.Time `json:"created_at"`
	}
)

var transferStatuses = map[transferv1.TransferStatus]string{
	transferv1.TransferStatus_TRANSFER_STATUS_PENDING:   "pending",
	transferv1.TransferStatus_TRANSFER_STATUS_HELD:      "held",
	transferv1.TransferStatus_TRANSFER_STATUS_COMPLETED: "completed",
	transferv1.TransferStatus_TRANSFER_STATUS_FAILED:    "failed",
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

	t := resp.GetTransfer()
	httpx.WriteJSON(w, r, http.StatusCreated, transferResponse{
		ID:        t.GetId(),
		Status:    transferStatuses[t.GetStatus()],
		From:      t.GetFromWalletId(),
		To:        t.GetToWalletId(),
		Amount:    money{Amount: t.GetAmount().GetAmountMinor(), Currency: t.GetAmount().GetCurrency()},
		CreatedAt: t.GetCreateTime().AsTime(),
	})
	return nil
}
