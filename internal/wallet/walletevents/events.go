package walletevents

import "github.com/google/uuid"

const (
	WalletCreated    = "wallet.created.v1"
	DepositCompleted = "wallet.deposit.completed.v1"
)

type Wallet struct {
	ID       uuid.UUID `json:"id"`
	OwnerID  uuid.UUID `json:"owner_id"`
	Currency string    `json:"currency"`
}

type Deposit struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	Wallet        Wallet    `json:"wallet"`
	Amount        int64     `json:"amount"`
}
