package auth

import (
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/auth/authevents"
)

func TestRegisterAnnouncesUserOnce(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	if _, err := svc.Register(t.Context(), u.Email, testPassword); err == nil {
		t.Fatal("second registration succeeded, want an error")
	}

	var n int
	err := svc.store.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE subject = $1 AND payload->'data'->>'email' = $2 AND payload->'data'->>'id' = $3`,
		authevents.UserRegistered, u.Email, u.ID.String()).Scan(&n)
	if err != nil {
		t.Fatalf("count events: %v", err)
	}
	if n != 1 {
		t.Errorf("%d events, want 1", n)
	}
}
