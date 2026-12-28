package notification

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/theaveasso/cnpg/internal/notification/notificationdb"
)

func TestSendNext(t *testing.T) {
	pool := newTestPool(t)
	if _, err := pool.Exec(t.Context(), `DELETE FROM emails WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	alice := newPerson("alice")
	mailer := &fakeMailer{}
	svc := NewService(pool, mailer)
	handle(t, svc, alice.registered(t))

	state := func() (status notificationdb.EmailStatus, attempts int, wait float64) {
		t.Helper()
		err := pool.QueryRow(t.Context(),
			`SELECT status, attempts, extract(epoch FROM next_attempt_at - now())::float8 FROM emails WHERE recipient = $1 ORDER BY id DESC LIMIT 1`,
			alice.email).Scan(&status, &attempts, &wait)
		if err != nil {
			t.Fatalf("read email: %v", err)
		}
		return status, attempts, wait
	}
	retryNow := func() {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `UPDATE emails SET next_attempt_at = now() WHERE recipient = $1`, alice.email); err != nil {
			t.Fatal(err)
		}
	}
	send := func(wantFound bool) {
		t.Helper()
		found, err := svc.sendNext(t.Context())
		if err != nil || found != wantFound {
			t.Fatalf("sendNext = %v, %v; want %v", found, err, wantFound)
		}
	}

	handle(t, svc, smallDeposit(t, alice))
	mailer.err = errors.New("connection refused")
	for attempt, wantWait := range []float64{30, 60, 120} {
		send(true)
		status, attempts, wait := state()
		if status != notificationdb.EmailStatusPending || attempts != attempt+1 || wait < wantWait-10 || wait > wantWait {
			t.Errorf("after failure %d: %s, %d attempts, next in %.0fs; want pending, next in %.0fs", attempt+1, status, attempts, wait, wantWait)
		}
		send(false)
		retryNow()
	}

	mailer.err = nil
	send(true)
	send(false)
	if status, _, _ := state(); status != notificationdb.EmailStatusSent {
		t.Errorf("status = %s, want sent", status)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != alice.email || mailer.sent[0].Subject != "You added $1.00" {
		t.Errorf("sent = %+v, want one email to alice", mailer.sent)
	}

	handle(t, svc, smallDeposit(t, alice))
	mailer.err = fmt.Errorf("%w: no such mailbox", ErrRejected)
	send(true)
	retryNow()
	send(false)
	if status, _, _ := state(); status != notificationdb.EmailStatusFailed {
		t.Errorf("status = %s, want failed", status)
	}

	mailer.err, mailer.sent = nil, nil
	const n = 20
	for range n {
		handle(t, svc, smallDeposit(t, alice))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				found, err := svc.sendNext(t.Context())
				if err != nil {
					t.Errorf("send: %v", err)
				}
				if !found {
					return
				}
			}
		})
	}
	wg.Wait()
	ids := map[string]bool{}
	for _, e := range mailer.sent {
		ids[e.ID] = true
	}
	if len(mailer.sent) != n || len(ids) != n {
		t.Errorf("4 senders sent %d emails, %d different, want %d", len(mailer.sent), len(ids), n)
	}
}
