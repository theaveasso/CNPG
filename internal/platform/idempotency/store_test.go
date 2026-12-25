package idempotency

import (
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func newTestStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL is not set")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return NewStore(pool, nil), pool
}

func testKey(t *testing.T, scope string, req any) Key {
	t.Helper()
	k, err := BuildKey("POST", "/things", scope, "key-1", req)
	if err != nil {
		t.Fatalf("build key: %v", err)
	}
	return k
}

func TestBuildKeyRequired(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", string(make([]byte, maxKeyLength+1))} {
		if _, err := BuildKey("POST", "/things", "scope", value, nil); !errors.Is(err, ErrKeyRequired) {
			t.Errorf("key of %d bytes: err = %v, want ErrKeyRequired", len(value), err)
		}
	}
}

func TestRunReplays(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	scope := uuid.NewString()
	runs := 0
	work := func(pgx.Tx) (Response, error) {
		runs++
		return NewResponse(201, map[string]int{"run": runs})
	}

	first, err := s.Run(t.Context(), testKey(t, scope, 1), work)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := s.Run(t.Context(), testKey(t, scope, 1), work)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if runs != 1 {
		t.Errorf("work ran %d times, want 1", runs)
	}
	if first.Replayed || !second.Replayed {
		t.Errorf("replayed = %v, %v, want false, true", first.Replayed, second.Replayed)
	}
	if second.Status != 201 || string(second.Body) != string(first.Body) {
		t.Errorf("replay = %d %s, want 201 %s", second.Status, second.Body, first.Body)
	}

	if _, err := s.Run(t.Context(), testKey(t, scope, 2), work); !errors.Is(err, ErrKeyReused) {
		t.Errorf("same key, other request: err = %v, want ErrKeyReused", err)
	}
	if _, err := s.Run(t.Context(), testKey(t, uuid.NewString(), 2), work); err != nil {
		t.Errorf("same key, other user: %v", err)
	}
}

func TestRunInProgress(t *testing.T) {
	t.Parallel()
	s, pool := newTestStore(t)
	k := testKey(t, uuid.NewString(), 1)
	ok := func(pgx.Tx) (Response, error) { return NewResponse(200, "ok") }

	_, err := s.Run(t.Context(), k, func(pgx.Tx) (Response, error) {
		if _, err := s.Run(t.Context(), k, ok); !errors.Is(err, ErrInProgress) {
			t.Errorf("while running: err = %v, want ErrInProgress", err)
		}
		return NewResponse(200, "ok")
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	abandoned := testKey(t, uuid.NewString(), 1)
	_, err = pool.Exec(t.Context(),
		`INSERT INTO idempotency_keys (scope, key, fingerprint, locked_at, expires_at)
		 VALUES ($1, $2, $3, now() - interval '1 hour', now() + interval '1 hour')`,
		abandoned.Scope, abandoned.Value, abandoned.FingerPrint)
	if err != nil {
		t.Fatalf("insert abandoned key: %v", err)
	}
	if _, err := s.Run(t.Context(), abandoned, ok); err != nil {
		t.Errorf("abandoned key: %v", err)
	}
}
