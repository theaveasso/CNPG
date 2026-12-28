package webhook

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

func TestNoticeFor(t *testing.T) {
	t.Parallel()
	alice, bob := uuid.New(), uuid.New()
	transfer := transferevents.Transfer{ID: uuid.New(), OwnerID: alice, Amount: 1500, Currency: "USD", FailureCode: "insufficient_funds"}
	moved := walletevents.Transfer{
		From:   walletevents.Wallet{ID: uuid.New(), OwnerID: alice, Currency: "USD"},
		To:     walletevents.Wallet{ID: uuid.New(), OwnerID: bob, Currency: "USD"},
		Amount: 1500,
	}
	refund := transfer
	refund.RefundOf = &transfer.ID
	refunded := moved
	refunded.RefundOf = &transfer.ID
	conversion := walletevents.Conversion{
		From: walletevents.Wallet{ID: uuid.New(), OwnerID: alice, Currency: "USD"},
		To:   walletevents.Wallet{ID: uuid.New(), OwnerID: alice, Currency: "KHR"},
		Sold: 2000, Bought: 8_004_937,
	}
	deposit := walletevents.Deposit{Wallet: walletevents.Wallet{ID: uuid.New(), OwnerID: bob, Currency: "USD"}, Amount: 700}

	tests := []struct {
		name  string
		kind  string
		data  any
		owner uuid.UUID
		as    string
		has   string
		hides string
	}{
		{"sent", transferevents.TransferCompleted, transfer, alice, transferevents.TransferCompleted, `"amount":1500`, bob.String()},
		{"failed", transferevents.TransferFailed, transfer, alice, transferevents.TransferFailed, "insufficient_funds", bob.String()},
		{"received", walletevents.TransferCompleted, moved, bob, TransferReceived, moved.From.ID.String(), alice.String()},
		{"deposit", walletevents.DepositCompleted, deposit, bob, walletevents.DepositCompleted, `"amount":700`, alice.String()},
		{"in review", transferevents.TransferReviewRequired, transfer, alice, transferevents.TransferReviewRequired, `"amount":1500`, bob.String()},
		{"refunded", transferevents.TransferRefunded, refund, alice, transferevents.TransferRefunded, `"refund_of":"` + transfer.ID.String(), bob.String()},
		{"got a refund", walletevents.TransferCompleted, refunded, bob, TransferReceived, `"refund_of":"` + transfer.ID.String(), alice.String()},
		{"converted", walletevents.ConversionCompleted, conversion, alice, walletevents.ConversionCompleted, `"bought":8004937`, bob.String()},
		{"not for endpoints", walletevents.WalletCreated, deposit.Wallet, uuid.Nil, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n, wanted, err := noticeFor(eventJSON(t, tt.kind, tt.data))
			if err != nil || wanted != (tt.as != "") {
				t.Fatalf("wanted = %v, err = %v", wanted, err)
			}
			if !wanted {
				return
			}
			if n.ownerID != tt.owner || n.payload.Type != tt.as {
				t.Errorf("notice = %s for %s, want %s for %s", n.payload.Type, n.ownerID, tt.as, tt.owner)
			}
			data := string(n.payload.Data)
			if !strings.Contains(data, tt.has) || strings.Contains(data, tt.hides) {
				t.Errorf("data = %s, want %s in it and no %s", data, tt.has, tt.hides)
			}
			if !slices.Contains(slices.Concat(slices.Collect(maps.Values(Subjects))...), tt.kind) {
				t.Errorf("nothing consumes %s", tt.kind)
			}
			if unknownEventType(tt.as) {
				t.Errorf("no endpoint can ask for %s", tt.as)
			}
		})
	}

	for _, bad := range []string{"{", "{}", `{"id":"0195f1c2-7d3e-7a10-9c4b-2f6e8d1a0b37","type":"transfer.completed.v1","data":7}`} {
		if _, _, err := noticeFor([]byte(bad)); !errors.Is(err, errUndecodable) {
			t.Errorf("noticeFor(%s): err = %v, want %v", bad, err, errUndecodable)
		}
	}
}
