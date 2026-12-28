package transfer

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/idempotency"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newPaid(t *testing.T, amount int64) (*Service, *fakeWallet, Transfer) {
	t.Helper()
	w := newFakeWallet(1000)
	svc := NewService(newTestPool(t), w, newSigner(t), testOptions(t))
	tr, err := svc.Create(t.Context(), uuid.New(), "pay", newRequest(amount))
	if err != nil || tr.Status != StatusCompleted {
		t.Fatalf("pay: %s, %v", tr.Status, err)
	}
	return svc, w, tr
}

func TestRefund(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	part := func(n int64) *int64 { return &n }

	steps := []struct {
		name   string
		key    string
		amount *int64
		want   error
		gives  int64
		bob    int64
	}{
		{"part", "r1", part(100), nil, 100, 200},
		{"retry pays once", "r1", part(100), nil, 100, 200},
		{"same key, another amount", "r1", part(50), idempotency.ErrKeyReused, 0, 200},
		{"no key", "", part(50), idempotency.ErrKeyRequired, 0, 200},
		{"more than what is left", "r2", part(201), ErrRefundTooBig, 0, 200},
		{"the rest", "r3", nil, nil, 200, 0},
		{"the rest, again", "r3", nil, nil, 200, 0},
		{"nothing left", "r4", nil, ErrRefundTooBig, 0, 0},
	}
	for _, tt := range steps {
		t.Run(tt.name, func(t *testing.T) {
			r, err := svc.Refund(t.Context(), bob, tt.key, paid.ID.String(), tt.amount)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			w.want(t, 1000-tt.bob, tt.bob)
			if err != nil {
				return
			}
			if r.Status != StatusCompleted || r.Amount != tt.gives || *r.RefundOf != paid.ID || r.ToWalletID != paid.FromWalletID {
				t.Errorf("refund = %+v, want %d back to the sender", r, tt.gives)
			}
			if of := w.holds[r.ID.String()].refundOf; of != paid.ID.String() {
				t.Errorf("the wallet was told it's a refund of %q, want %s", of, paid.ID)
			}
			if n := countEvents(t, svc.pool, transferevents.TransferRefunded, r.ID); n != 1 {
				t.Errorf("%d refunded events, want 1", n)
			}
			if n := countEvents(t, svc.pool, transferevents.TransferCompleted, r.ID); n != 0 {
				t.Errorf("%d completed events, want none", n)
			}
		})
	}

	v, err := svc.Get(t.Context(), paid.OwnerID, paid.ID.String())
	if err != nil || v.Refunded != 300 {
		t.Errorf("refunded = %d, %v; want 300", v.Refunded, err)
	}
	u, err := svc.Usage(t.Context(), bob)
	if err != nil || u.Recent.Count != 0 {
		t.Errorf("usage = %+v, %v; want refunds not to count", u.Recent, err)
	}
}

func TestRefundRefuses(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	w.bobID = paid.OwnerID
	refund, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), nil)
	if err != nil {
		t.Fatalf("refund: %v", err)
	}
	review, waiting := newReview(t, newFakeWallet(risky))
	zero := int64(0)

	tests := []struct {
		name   string
		svc    *Service
		user   uuid.UUID
		id     string
		amount *int64
		want   error
	}{
		{"sender", svc, paid.OwnerID, paid.ID.String(), nil, ErrNotReceiver},
		{"stranger", svc, uuid.New(), paid.ID.String(), nil, apperr.ErrNotFound},
		{"unknown transfer", svc, bob, uuid.NewString(), nil, apperr.ErrNotFound},
		{"a refund", svc, paid.OwnerID, refund.ID.String(), nil, ErrRefundOfRefund},
		{"not completed", review, *waiting.ReceiverID, waiting.ID.String(), nil, apperr.ErrNotFound},
		{"zero", svc, bob, paid.ID.String(), &zero, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.svc.Refund(t.Context(), tt.user, "key-"+tt.name, tt.id, tt.amount)
			if _, invalid := errors.AsType[*apperr.ValidationError](err); tt.want == nil && !invalid {
				t.Errorf("err = %v, want a validation error", err)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestRefundsNeverExceedTheTransfer(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	w.mu.Lock()
	w.bob += 10_000
	w.mu.Unlock()

	amount := int64(70)
	warm(t, svc.pool)
	var mu sync.Mutex
	done := 0
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			_, err := svc.Refund(t.Context(), bob, fmt.Sprint("r", i), paid.ID.String(), &amount)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				done++
			case !errors.Is(err, ErrRefundTooBig):
				t.Errorf("refund: %v", err)
			}
		})
	}
	wg.Wait()
	if done != 4 {
		t.Errorf("%d refunds of 70 went through, want 4 of a 300 transfer", done)
	}
	w.want(t, 980, 10_020)
}

func TestRefundSameKeyConcurrent(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	amount := int64(100)
	warm(t, svc.pool)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), &amount)
			if err != nil && !errors.Is(err, idempotency.ErrInProgress) {
				t.Errorf("refund: %v", err)
			}
		})
	}
	wg.Wait()
	w.want(t, 800, 200)
}

func TestFailedRefundGivesItsShareBack(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	w.mu.Lock()
	w.bob = 0
	w.mu.Unlock()
	r, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), nil)
	if err != nil || r.Status != StatusFailed || r.FailureCode != "insufficient_funds" {
		t.Fatalf("refund = %s %q, %v; want failed insufficient_funds", r.Status, r.FailureCode, err)
	}

	w.mu.Lock()
	w.bob = 300
	w.mu.Unlock()
	if r, err = svc.Refund(t.Context(), bob, "r2", paid.ID.String(), nil); err != nil || r.Amount != 300 || r.Status != StatusCompleted {
		t.Errorf("refund = %+v, %v; want all 300", r, err)
	}
}

func TestRefundResumesAfterFault(t *testing.T) {
	t.Parallel()
	for _, f := range []fault{{"describe", false}, {"place", true}, {"capture", false}, {"capture", true}} {
		t.Run(fmt.Sprint(f), func(t *testing.T) {
			t.Parallel()
			svc, w, paid := newPaid(t, 300)
			bob := w.bobID
			w.fault = f
			if _, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), nil); status.Code(err) != codes.Unavailable {
				t.Fatalf("err = %v, want unavailable", err)
			}
			w.fault = fault{}
			if _, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), nil); err != nil {
				t.Fatalf("retry: %v", err)
			}
			w.want(t, 1000, 0)
		})
	}
}

func TestRefundOfAnOldTransfer(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	bob := w.bobID
	exec(t, svc.pool, `UPDATE transfers SET receiver_id = NULL WHERE id = $1`, paid.ID)
	if _, err := svc.Refund(t.Context(), uuid.New(), "r1", paid.ID.String(), nil); !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("stranger: err = %v, want not found", err)
	}
	if _, err := svc.Refund(t.Context(), bob, "r1", paid.ID.String(), nil); err != nil {
		t.Errorf("receiver: %v", err)
	}
	w.want(t, 1000, 0)
}

func TestMigratingDownKeepsRefunds(t *testing.T) {
	t.Parallel()
	admin := newTestPool(t)
	name := "test_" + uuid.NewString()
	exec(t, admin, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	c := admin.Config().ConnConfig
	url := fmt.Sprintf("%s:%s@%s:%d/%s?sslmode=disable", c.User, c.Password, c.Host, c.Port, name)
	pool, err := postgres.Open(t.Context(), postgres.Options{URL: "postgres://" + url, MaxConns: 5, Migrations: db.Migrations("transfer"), Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	migrated := func(do func(m *migrate.Migrate) error) error {
		t.Helper()
		src, err := iofs.New(db.Migrations("transfer"), ".")
		if err != nil {
			t.Fatal(err)
		}
		m, err := migrate.NewWithSourceInstance("iofs", src, "pgx5://"+url)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		return do(m)
	}

	w := newFakeWallet(1000)
	svc := NewService(pool, w, newSigner(t), testOptions(t))
	paid, err := svc.Create(t.Context(), uuid.New(), "pay", newRequest(300))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated(func(m *migrate.Migrate) error { return errors.Join(m.Migrate(3), m.Up()) }); err != nil {
		t.Fatalf("down and up without refunds: %v", err)
	}
	pool.Reset()

	amount := int64(200)
	if _, err := svc.Refund(t.Context(), w.bobID, "r1", paid.ID.String(), &amount); err != nil {
		t.Fatal(err)
	}
	if err := migrated(func(m *migrate.Migrate) error { return m.Migrate(3) }); err == nil || !strings.Contains(err.Error(), "there are refunds") {
		t.Fatalf("down with a refund: err = %v, want it refused", err)
	}
	if err := migrated(func(m *migrate.Migrate) error { return errors.Join(m.Force(6), m.Up()) }); err != nil {
		t.Fatalf("up again: %v", err)
	}
	pool.Reset()
	if _, err := svc.Refund(t.Context(), w.bobID, "r2", paid.ID.String(), &amount); !errors.Is(err, ErrRefundTooBig) {
		t.Errorf("200 more of 300: err = %v, want ErrRefundTooBig", err)
	}
}
