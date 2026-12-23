package idempotency

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/theaveasso/cnpg/internal/platform/idempotency/idempotencydb"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

const (
	StatusInProgres = idempotencydb.IdempotencyStatusInProgress
	StatusCompleted = idempotencydb.IdempotencyStatusCompleted

	TTLSeconds     = 24 * 60 * 60
	leaseSeconds   = 60
	releaseTimeout = 5 * time.Second
)

type Store struct {
	cache *redis.Client
	pool  *pgxpool.Pool
	q     *idempotencydb.Queries
}

func NewStore(pool *pgxpool.Pool, cache *redis.Client) *Store {
	return &Store{cache: cache, pool: pool, q: idempotencydb.New(pool)}
}

func (s *Store) Run(ctx context.Context, k Key, work func(tx pgx.Tx) (Response, error)) (Response, error) {
	if resp, err := s.cached(ctx, k); err != nil || resp.Replayed {
		return resp, err
	}

	resp, err := s.claim(ctx, k)
	if err != nil {
		return Response{}, err
	}

	if resp.Replayed {
		s.remember(ctx, k, resp)
		return resp, nil
	}

	resp, err = s.execute(ctx, k, work)
	if err != nil {
		s.release(ctx, k)
		return Response{}, err
	}
	s.remember(ctx, k, resp)
	return resp, nil
}

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx, q *idempotencydb.Queries) error) error {
	return postgres.Retry(ctx, func() error {
		return s.tryTx(ctx, fn)
	})
}

func (s *Store) tryTx(ctx context.Context, fn func(tx pgx.Tx, q *idempotencydb.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := fn(tx, s.q.WithTx(tx)); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

func (s *Store) claim(ctx context.Context, k Key) (Response, error) {
	var resp Response
	err := s.inTx(ctx, func(_ pgx.Tx, q *idempotencydb.Queries) error {
		inserted, err := q.ClaimKey(ctx, idempotencydb.ClaimKeyParams{
			Scope:       k.Scope,
			Key:         k.Value,
			Fingerprint: k.FingerPrint,
			TtlSeconds:  TTLSeconds,
		})
		if err != nil {
			return fmt.Errorf("claim: %w", err)
		}
		if inserted == 1 {
			resp = Response{}
			return nil
		}
		resp, err = s.existing(ctx, q, k)
		return err
	})
	if err != nil {
		return Response{}, err
	}
	return resp, nil
}

func (s *Store) existing(ctx context.Context, q *idempotencydb.Queries, k Key) (Response, error) {
	row, err := q.LockKey(ctx, idempotencydb.LockKeyParams{
		LeaseSeconds: leaseSeconds,
		Scope:        k.Scope,
		Key:          k.Value,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Response{}, ErrInProgress
	}
	if err != nil {
		return Response{}, fmt.Errorf("lock key: %w", err)
	}

	switch {
	case !bytes.Equal(row.Fingerprint, k.FingerPrint):
		return Response{}, ErrKeyReused
	case row.Status == StatusCompleted:
		return Response{Status: int(*row.ResponseCode), Body: row.ResponseBody, Replayed: true}, nil
	case !row.Abandoned:
		return Response{}, ErrInProgress
	}

	if err := q.TakeOverKey(ctx, idempotencydb.TakeOverKeyParams{
		Scope: k.Scope,
		Key:   k.Value,
	}); err != nil {
		return Response{}, fmt.Errorf("take over key: %w", err)
	}
	return Response{}, nil
}

func (s *Store) execute(ctx context.Context, k Key, work func(tx pgx.Tx) (Response, error)) (Response, error) {
	var resp Response
	err := s.inTx(ctx, func(tx pgx.Tx, q *idempotencydb.Queries) error {
		var err error
		resp, err = work(tx)
		if err != nil {
			return err
		}

		code := int32(resp.Status)
		completed, err := q.CompleteKey(ctx, idempotencydb.CompleteKeyParams{
			ResponseCode: &code,
			ResponseBody: resp.Body,
			Scope:        k.Scope,
			Key:          k.Value,
		})
		if err != nil {
			return fmt.Errorf("complete key: %w", err)
		}
		if completed == 0 {
			return ErrInProgress
		}
		return nil
	})
	if err != nil {
		return Response{}, err
	}
	return resp, nil
}

func (s *Store) release(ctx context.Context, k Key) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()

	if err := s.q.ReleaseKey(ctx, idempotencydb.ReleaseKeyParams{Scope: k.Scope, Key: k.Value}); err != nil {
		slog.WarnContext(ctx, "release key", "err", err)
	}
}

func (s *Store) Cleanup(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		deleted, err := s.q.DeleteExpiredKeys(ctx)
		if err != nil {
			slog.WarnContext(ctx, "delete expired keys", "err", err)
			continue
		}
		slog.InfoContext(ctx, "deleted expired keys", "count", deleted)
	}
}
