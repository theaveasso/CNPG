package wallet

import (
	"time"

	"github.com/google/uuid"
)

type (
	walletResponse struct {
		ID        uuid.UUID  `json:"id"`
		OwnerID   *uuid.UUID `json:"owner_id"`
		Currency  string     `json:"currency"`
		CreatedAt time.Time  `json:"created_at"`
	}
	balanceResponse struct {
		WalletID uuid.UUID `json:"wallet_id"`
		Balance  Money     `json:"balance"`
	}
	depositResponse struct {
		TransactionID uuid.UUID `json:"transaction_id"`
		WalletID      uuid.UUID `json:"wallet_id"`
		Amount        Money     `json:"amount"`
		CreatedAt     time.Time `json:"created_at"`
	}
	entryResponse struct {
		ID            int64     `json:"id"`
		TransactionID uuid.UUID `json:"transaction_id"`
		Direction     Direction `json:"direction"`
		Amount        Money     `json:"amount"`
		CreatedAt     time.Time `json:"created_at"`
	}
	entriesResponse struct {
		Entries    []entryResponse `json:"entries"`
		NextCursor string          `json:"next_cursor,omitempty"`
	}
	transferResponse struct {
		TransactionID uuid.UUID `json:"transaction_id"`
		From          uuid.UUID `json:"from"`
		To            uuid.UUID `json:"to"`
		Amount        Money     `json:"amount"`
		CreatedAt     time.Time `json:"created_at"`
	}
)

func toWallet(a Account) walletResponse {
	return walletResponse{ID: a.ID, OwnerID: a.OwnerID, Currency: a.Currency, CreatedAt: a.CreatedAt}
}

func toBalance(ab AccountBalance) balanceResponse {
	return balanceResponse{WalletID: ab.AccountID, Balance: Money{Amount: ab.Balance, Currency: ab.Currency}}
}

func toDeposit(ownerID string, amount Money, tx Transaction) depositResponse {
	owner, _ := uuid.Parse(ownerID)
	return depositResponse{TransactionID: tx.ID, WalletID: owner, Amount: amount, CreatedAt: tx.CreatedAt}
}

func toEntries(page EntryPage) entriesResponse {
	out := entriesResponse{
		Entries:    make([]entryResponse, len(page.Entries)),
		NextCursor: page.NextCursor,
	}
	for i, e := range page.Entries {
		out.Entries[i] = entryResponse{
			ID:            e.ID,
			TransactionID: e.TransactionID,
			Direction:     e.Direction,
			Amount:        Money{Amount: e.Amount, Currency: e.Currency},
			CreatedAt:     e.CreatedAt,
		}
	}
	return out
}

func toTransferResponse(transfer Transfer) transferResponse {
	return transferResponse{
		TransactionID: transfer.TransactionID,
		From:          transfer.From,
		To:            transfer.To,
		Amount:        transfer.Amount,
		CreatedAt:     transfer.CreatedAt,
	}
}
