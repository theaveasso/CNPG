package idempotency

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

const cacheTTL = time.Hour

type cacheResponse struct {
	Fingerprint []byte `json:"fingerprint"`
	Status      int    `json:"status"`
	Body        []byte `json:"body"`
}

func cacheKey(k Key) string {
	return "idempotency:" + k.Scope + ":" + k.Value
}

func (s *Store) cached(ctx context.Context, k Key) (Response, error) {
	if s.cache == nil {
		return Response{}, nil
	}

	data, err := s.cache.Get(ctx, cacheKey(k)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			slog.WarnContext(ctx, "idempotency cache unavailable, using postgres", "err", err)
		}
		return Response{}, nil
	}

	var c cacheResponse
	if err := json.Unmarshal(data, &c); err != nil {
		slog.WarnContext(ctx, "idempotency cache: bad entry", "key", cacheKey(k), "err", err)
		return Response{}, nil
	}

	if !bytes.Equal(k.FingerPrint, c.Fingerprint) {
		return Response{}, ErrKeyReused
	}

	return Response{Status: c.Status, Body: c.Body, Replayed: true}, nil
}

func (s *Store) remember(ctx context.Context, k Key, resp Response) {
	if s.cache == nil {
		return
	}

	data, err := json.Marshal(cacheResponse{Fingerprint: k.FingerPrint, Status: resp.Status, Body: resp.Body})
	if err == nil {
		err = s.cache.Set(ctx, cacheKey(k), data, cacheTTL).Err()
	}
	if err != nil {
		slog.WarnContext(ctx, "idempotency cache unavailable, response not cached", "err", err)
	}
}
