// Package webhook tells users' own servers about their money: signed, retried and logged.
package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/webhook/signature"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
)

const (
	// Every secret that still signs adds to the header of every delivery.
	maxSecrets       = 5
	MaxSecretOverlap = 7 * 24 * time.Hour
)

var (
	ErrEndpointNotFound = fmt.Errorf("webhook endpoint %w", apperr.ErrNotFound)
	ErrDeliveryNotFound = fmt.Errorf("webhook delivery %w", apperr.ErrNotFound)
	ErrBeingSent        = fmt.Errorf("%w: the delivery is being sent right now", apperr.ErrConflict)
	ErrEndpointDisabled = apperr.NewRule("endpoint_disabled", "the endpoint is disabled: enable it first")
	ErrTooManySecrets   = apperr.NewRule("too_many_secrets", "the secret was replaced too often: wait for an old one to expire, or set overlap_seconds to 0")
)

type Options struct {
	Guard         Guard
	MaxEndpoints  int           // for each user
	SecretOverlap time.Duration // how long an old secret signs after it was replaced
}

type Service struct {
	pool   *pgxpool.Pool
	q      *webhookdb.Queries
	sealer *Sealer
	wake   func()
	opts   Options
}

// NewService returns a Service that calls wake when there is something to deliver.
func NewService(pool *pgxpool.Pool, sealer *Sealer, wake func(), opts Options) *Service {
	return &Service{pool: pool, q: webhookdb.New(pool), sealer: sealer, wake: wake, opts: opts}
}

type Endpoint struct {
	webhookdb.WebhookEndpoint
	OldSecretExpiresAt *time.Time
}

func (s *Service) CreateEndpoint(ctx context.Context, owner uuid.UUID, url string, eventTypes []string) (Endpoint, string, error) {
	var v apperr.ValidationError
	s.checkURL(url, &v)
	eventTypes = checkEventTypes(eventTypes, &v)
	if err := v.Err(); err != nil {
		return Endpoint{}, "", err
	}

	id, secret := uuid.Must(uuid.NewV7()), signature.NewSecret()
	err := s.inTx(ctx, func(q *webhookdb.Queries) error {
		if err := q.LockOwner(ctx, owner); err != nil {
			return err
		}
		n, err := q.CountEndpoints(ctx, owner)
		if err != nil {
			return err
		}
		if n >= int64(s.opts.MaxEndpoints) {
			return apperr.NewRule("too_many_endpoints", fmt.Sprintf("you can have at most %d webhook endpoints", s.opts.MaxEndpoints))
		}
		err = q.InsertEndpoint(ctx, webhookdb.InsertEndpointParams{ID: id, OwnerID: owner, Url: url, EventTypes: eventTypes})
		if err != nil {
			return err
		}
		return q.InsertSecret(ctx, webhookdb.InsertSecretParams{EndpointID: id, Sealed: s.sealer.seal(id, secret)})
	})
	if err != nil {
		return Endpoint{}, "", fmt.Errorf("create endpoint: %w", err)
	}
	e, err := s.Endpoint(ctx, owner, id)
	return e, secret, err
}

func (s *Service) Endpoints(ctx context.Context, owner uuid.UUID) ([]Endpoint, error) {
	return s.endpoints(ctx, owner, nil)
}

func (s *Service) Endpoint(ctx context.Context, owner, id uuid.UUID) (Endpoint, error) {
	found, err := s.endpoints(ctx, owner, &id)
	if err != nil {
		return Endpoint{}, err
	}
	if len(found) == 0 {
		return Endpoint{}, ErrEndpointNotFound
	}
	return found[0], nil
}

func (s *Service) endpoints(ctx context.Context, owner uuid.UUID, id *uuid.UUID) ([]Endpoint, error) {
	rows, err := s.q.ListEndpoints(ctx, webhookdb.ListEndpointsParams{OwnerID: owner, ID: id})
	if err != nil {
		return nil, fmt.Errorf("list endpoints: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	secrets, err := s.q.ListOldSecrets(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list old secrets: %w", err)
	}
	expires := make(map[uuid.UUID]*time.Time, len(secrets))
	for _, secret := range secrets {
		expires[secret.EndpointID] = secret.ExpiresAt
	}
	endpoints := make([]Endpoint, len(rows))
	for i, row := range rows {
		endpoints[i] = Endpoint{WebhookEndpoint: row, OldSecretExpiresAt: expires[row.ID]}
	}
	return endpoints, nil
}

// UpdateEndpoint changes what isn't nil.
func (s *Service) UpdateEndpoint(ctx context.Context, owner, id uuid.UUID, url *string, eventTypes []string) (Endpoint, error) {
	var v apperr.ValidationError
	if url != nil {
		s.checkURL(*url, &v)
	}
	if eventTypes != nil {
		eventTypes = checkEventTypes(eventTypes, &v)
	}
	if err := v.Err(); err != nil {
		return Endpoint{}, err
	}
	n, err := s.q.UpdateEndpoint(ctx, webhookdb.UpdateEndpointParams{ID: id, OwnerID: owner, Url: url, EventTypes: eventTypes})
	if err != nil {
		return Endpoint{}, fmt.Errorf("update endpoint: %w", err)
	}
	if n == 0 {
		return Endpoint{}, ErrEndpointNotFound
	}
	return s.Endpoint(ctx, owner, id)
}

func (s *Service) DeleteEndpoint(ctx context.Context, owner, id uuid.UUID) error {
	n, err := s.q.DeleteEndpoint(ctx, webhookdb.DeleteEndpointParams{ID: id, OwnerID: owner})
	if err != nil {
		return fmt.Errorf("delete endpoint: %w", err)
	}
	if n == 0 {
		return ErrEndpointNotFound
	}
	return nil
}

// RotateSecret returns a new secret. The old ones keep signing for overlap, or for the
// time in the settings when it is nil. Zero ends them now, for a secret that leaked.
func (s *Service) RotateSecret(ctx context.Context, owner, id uuid.UUID, overlap *time.Duration) (Endpoint, string, error) {
	keep := s.opts.SecretOverlap
	if overlap != nil {
		keep = *overlap
	}
	if keep < 0 || keep > MaxSecretOverlap {
		var v apperr.ValidationError
		v.Add("overlap_seconds", fmt.Sprintf("must be between 0 and %d", int(MaxSecretOverlap.Seconds())))
		return Endpoint{}, "", v.Err()
	}

	secret := signature.NewSecret()
	err := s.onEndpoint(ctx, owner, id, func(q *webhookdb.Queries, _ webhookdb.WebhookEndpoint) error {
		if err := q.ExpireSecrets(ctx, webhookdb.ExpireSecretsParams{EndpointID: id, OverlapSeconds: keep.Seconds()}); err != nil {
			return err
		}
		if err := q.DeleteExpiredSecrets(ctx, id); err != nil {
			return err
		}
		n, err := q.CountSecrets(ctx, id)
		if err != nil {
			return err
		}
		if n >= maxSecrets {
			return ErrTooManySecrets
		}
		return q.InsertSecret(ctx, webhookdb.InsertSecretParams{EndpointID: id, Sealed: s.sealer.seal(id, secret)})
	})
	if err != nil {
		return Endpoint{}, "", fmt.Errorf("rotate secret: %w", err)
	}
	e, err := s.Endpoint(ctx, owner, id)
	return e, secret, err
}

// EnableEndpoint also sends what waited while the endpoint was disabled.
func (s *Service) EnableEndpoint(ctx context.Context, owner, id uuid.UUID) (Endpoint, error) {
	err := s.onEndpoint(ctx, owner, id, func(q *webhookdb.Queries, e webhookdb.WebhookEndpoint) error {
		if e.DisabledAt == nil {
			return nil
		}
		if err := q.EnableEndpoint(ctx, id); err != nil {
			return err
		}
		return q.ReleaseHeld(ctx, id)
	})
	if err != nil {
		return Endpoint{}, fmt.Errorf("enable endpoint: %w", err)
	}
	s.wake()
	return s.Endpoint(ctx, owner, id)
}

// Ping sends a test delivery, through the same queue as the real ones. It is never retried.
func (s *Service) Ping(ctx context.Context, owner, id uuid.UUID) (uuid.UUID, error) {
	e, err := s.Endpoint(ctx, owner, id)
	if err != nil {
		return uuid.Nil, err
	}
	if e.DisabledAt != nil {
		return uuid.Nil, ErrEndpointDisabled
	}
	payload, err := newPing(id)
	if err != nil {
		return uuid.Nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return uuid.Nil, fmt.Errorf("encode ping: %w", err)
	}
	delivery, err := s.q.InsertDelivery(ctx, webhookdb.InsertDeliveryParams{
		EndpointID: id, EventID: payload.ID, EventType: payload.Type, Payload: body, TraceContext: telemetry.Carry(ctx),
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert ping: %w", err)
	}
	s.wake()
	return delivery, nil
}

// CheckKey fails when the key isn't the one the saved secrets were sealed with. Found out
// later, no delivery could be signed.
func (s *Service) CheckKey(ctx context.Context) error {
	row, err := s.q.AnySecret(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check secret key: %w", err)
	}
	_, err = s.sealer.open(row.EndpointID, row.Sealed)
	return err
}

func (s *Service) onEndpoint(ctx context.Context, owner, id uuid.UUID, fn func(*webhookdb.Queries, webhookdb.WebhookEndpoint) error) error {
	return s.inTx(ctx, func(q *webhookdb.Queries) error {
		e, err := q.LockEndpoint(ctx, webhookdb.LockEndpointParams{ID: id, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrEndpointNotFound
		}
		if err != nil {
			return err
		}
		return fn(q, e)
	})
}

func (s *Service) inTx(ctx context.Context, fn func(*webhookdb.Queries) error) error {
	return postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error { return fn(s.q.WithTx(tx)) })
}

func (s *Service) checkURL(url string, v *apperr.ValidationError) {
	if err := s.opts.Guard.checkURL(url); err != nil {
		v.Add("url", err.Error())
	}
}

func checkEventTypes(types []string, v *apperr.ValidationError) []string {
	if len(types) == 0 || slices.ContainsFunc(types, unknownEventType) {
		v.Add("event_types", "must list one or more of "+strings.Join(EventTypes, ", "))
	}
	types = slices.Clone(types)
	slices.Sort(types)
	return slices.Compact(types)
}
