package transfer

import (
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func TestStuckTransfersShow(t *testing.T) {
	pool := newTestPool(t)
	want := func(name string, unfinished, atLeast, atMost float64) {
		t.Helper()
		if got := postgres.QueryNumber(pool, unfinishedSQL); got != unfinished {
			t.Errorf("%s: %v unfinished, want %v", name, got, unfinished)
		}
		if got := postgres.QueryNumber(pool, stuckSQL); got < atLeast || got > atMost {
			t.Errorf("%s: the oldest step is %v seconds, want %v to %v", name, got, atLeast, atMost)
		}
	}
	want("nothing", 0, 0, 0)

	owner := uuid.New()
	forget(t, pool, owner)
	add := func(status, updated, reviewExpires string) {
		t.Helper()
		exec(t, pool, `INSERT INTO transfers (id, owner_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, status, created_at, updated_at, review_expires_at)
			VALUES (gen_random_uuid(), $1, gen_random_uuid()::text, gen_random_uuid(), gen_random_uuid(), 1, 'USD', $2::text::transfer_status,
				now() - interval '1 day', now() - $3::text::interval, now() + $4::text::interval)`, owner, status, updated, reviewExpires)
	}
	add("completed", "1 day", "0")
	add("in_review", "20 hours", "4 hours")
	want("a review with time left", 0, 0, 0)
	add("held", "5 seconds", "0")
	want("held after a long review", 1, 5, 20)
	add("pending", "10 minutes", "0")
	want("stuck", 2, 600, 620)
	add("in_review", "2 days", "-1 hour")
	want("a review nobody ended", 2, 3600, 3620)
}
