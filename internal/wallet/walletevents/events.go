package walletevents

import "github.com/google/uuid"

const (
	WalletCreated       = "wallet.created.v1"
	DepositCompleted    = "wallet.deposit.completed.v1"
	TransferCompleted   = "wallet.transfer.completed.v1"
	ConversionCompleted = "wallet.conversion.completed.v1"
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

// Conversion is one user's money moving between two of their wallets. Sold and Fee
// left From, and Bought reached To. Spread is in To's currency and already out of Bought.
type Conversion struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	QuoteID       uuid.UUID `json:"quote_id"`
	From          Wallet    `json:"from"`
	To            Wallet    `json:"to"`
	Sold          int64     `json:"sold"`
	Fee           int64     `json:"fee"`
	Bought        int64     `json:"bought"`
	Spread        int64     `json:"spread"`
	Pair          string    `json:"pair"`
	Rate          string    `json:"rate"`
}

type Transfer struct {
	TransactionID uuid.UUID  `json:"transaction_id"`
	From          Wallet     `json:"from"`
	To            Wallet     `json:"to"`
	Amount        int64      `json:"amount"`
	RefundOf      *uuid.UUID `json:"refund_of,omitempty"` // the transfer this gives money back from
}
