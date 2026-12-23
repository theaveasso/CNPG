package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/internal/auth/authdb"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

var (
	ErrEmailTaken          = fmt.Errorf("%w: email already registered", apperr.ErrConflict)
	ErrUserNotFound        = fmt.Errorf("user %w", apperr.ErrNotFound)
	ErrInvalidRefreshToken = fmt.Errorf("%w: invalid refresh token", apperr.ErrUnauthenticated)
)

type User struct {
	ID        uuid.UUID
	Email     string
	CreatedAt time.Time
}

type Store struct {
	pool *pgxpool.Pool
	q    *authdb.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: authdb.New(pool)}
}

func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (User, error) {
	u, err := s.q.CreateUser(ctx, authdb.CreateUserParams{Email: email, PasswordHash: passwordHash})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		return User{}, ErrEmailTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	return toUser(u), nil
}

func (s *Store) GetUser(ctx context.Context, id uuid.UUID) (User, error) {
	u, err := s.q.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user %s: %w", id, err)
	}
	return toUser(u), nil
}

func (s *Store) GetCredentials(ctx context.Context, email string) (uuid.UUID, string, error) {
	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", ErrUserNotFound
	}
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("get credentials: %w", err)
	}
	return u.ID, u.PasswordHash, nil
}

func (s *Store) StartSession(ctx context.Context, userID uuid.UUID, tokenHash []byte, expiresAt time.Time) error {
	err := s.q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
		UserID:    userID,
		TokenHash: tokenHash,
		FamilyID:  uuid.New(),
		ExpiresAt: expiresAt,
	})
	if err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	return nil
}

func (s *Store) RotateSession(ctx context.Context, oldHash, newHash []byte, expiresAt time.Time) (uuid.UUID, error) {
	var old authdb.RefreshToken
	var reused bool
	err := s.inTx(ctx, func(q *authdb.Queries) error {
		var err error
		old, err = q.GetRefreshTokenForUpdate(ctx, oldHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidRefreshToken
		}
		if err != nil {
			return fmt.Errorf("lock refresh token: %w", err)
		}
		if old.RevokedAt.Valid || !old.ExpiresAt.After(time.Now()) {
			return ErrInvalidRefreshToken
		}

		reused = old.RotatedAt.Valid
		if reused {
			_, err := q.RevokeFamily(ctx, old.FamilyID)
			return err
		}

		if err := q.RotateRefreshToken(ctx, old.ID); err != nil {
			return fmt.Errorf("retire refresh token: %w", err)
		}
		return q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
			UserID:    old.UserID,
			TokenHash: newHash,
			FamilyID:  old.FamilyID,
			ParentID:  &old.ID,
			ExpiresAt: expiresAt,
		})
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("rotate session: %w", err)
	}
	if reused {
		slog.WarnContext(ctx, "refresh token reused, session revoked", "user_id", old.UserID, "family_id", old.FamilyID)
		return uuid.Nil, ErrInvalidRefreshToken
	}
	return old.UserID, nil
}

func (s *Store) EndSession(ctx context.Context, tokenHash []byte) error {
	if _, err := s.q.RevokeFamilyOf(ctx, tokenHash); err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, fn func(q *authdb.Queries) error) error {
	return postgres.Retry(ctx, func() error {
		return s.tryTx(ctx, fn)
	})
}

func (s *Store) tryTx(ctx context.Context, fn func(q *authdb.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func toUser(u authdb.User) User {
	return User{ID: u.ID, Email: u.Email, CreatedAt: u.CreatedAt}
}
