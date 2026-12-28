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
	"github.com/theaveasso/cnpg/internal/platform/audit"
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
	Roles     []string
	CreatedAt time.Time
}

type Store struct {
	pool   *pgxpool.Pool
	q      *authdb.Queries
	limits LoginLimits
}

func NewStore(pool *pgxpool.Pool, limits LoginLimits) *Store {
	return &Store{pool: pool, q: authdb.New(pool), limits: limits}
}

func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (User, error) {
	var u authdb.User
	err := s.inTx(ctx, func(tx pgx.Tx, q *authdb.Queries) (err error) {
		if u, err = q.CreateUser(ctx, authdb.CreateUserParams{Email: email, PasswordHash: passwordHash}); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Actor: audit.User(u.ID), Action: "user.registered", Target: audit.User(u.ID)})
	})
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

func (s *Store) GetCredentials(ctx context.Context, email string) (User, string, error) {
	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, "", ErrUserNotFound
	}
	if err != nil {
		return User{}, "", fmt.Errorf("get credentials: %w", err)
	}
	return toUser(u), u.PasswordHash, nil
}

func (s *Store) StartSession(ctx context.Context, a attempt, userID uuid.UUID, tokenHash []byte, expiresAt time.Time) error {
	family := uuid.New()
	err := s.inTx(ctx, func(tx pgx.Tx, q *authdb.Queries) error {
		if err := a.succeeded(ctx, q); err != nil {
			return err
		}
		err := q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
			UserID:    userID,
			TokenHash: tokenHash,
			FamilyID:  family,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{
			Actor: audit.User(userID), Action: "login.succeeded", Target: audit.User(userID), Details: map[string]any{"session": family},
		})
	})
	if err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	return nil
}

func (s *Store) RotateSession(ctx context.Context, oldHash, newHash []byte, expiresAt time.Time) (User, error) {
	var old authdb.RefreshToken
	var user authdb.User
	var reused bool
	err := s.inTx(ctx, func(tx pgx.Tx, q *authdb.Queries) error {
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
			if _, err := q.RevokeFamily(ctx, old.FamilyID); err != nil {
				return err
			}
			return audit.Record(ctx, tx, audit.Event{
				Action: "session.token_reused", Target: audit.User(old.UserID), Details: map[string]any{"session": old.FamilyID},
			})
		}

		if err := q.RotateRefreshToken(ctx, old.ID); err != nil {
			return fmt.Errorf("retire refresh token: %w", err)
		}
		// A role can have changed since the last token.
		if user, err = q.GetUserByID(ctx, old.UserID); err != nil {
			return fmt.Errorf("get user: %w", err)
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
		return User{}, fmt.Errorf("rotate session: %w", err)
	}
	if reused {
		slog.WarnContext(ctx, "refresh token reused, session revoked", "user_id", old.UserID, "family_id", old.FamilyID)
		return User{}, ErrInvalidRefreshToken
	}
	return toUser(user), nil
}

func (s *Store) EndSession(ctx context.Context, tokenHash []byte) error {
	err := s.inTx(ctx, func(tx pgx.Tx, q *authdb.Queries) error {
		users, err := q.RevokeFamilyOf(ctx, tokenHash)
		if err != nil || len(users) == 0 {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Actor: audit.User(users[0]), Action: "session.ended", Target: audit.User(users[0])})
	})
	if err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

// GrantRole and RevokeRole are for commands: the service itself may not change roles.
// changed is false if there was nothing to do.
func (s *Store) GrantRole(ctx context.Context, email, role string) (changed bool, err error) {
	return s.changeRole(ctx, "role.granted", email, role, func(q *authdb.Queries) (authdb.User, error) {
		return q.GrantRole(ctx, authdb.GrantRoleParams{Email: email, Role: role})
	})
}

func (s *Store) RevokeRole(ctx context.Context, email, role string) (changed bool, err error) {
	return s.changeRole(ctx, "role.revoked", email, role, func(q *authdb.Queries) (authdb.User, error) {
		return q.RevokeRole(ctx, authdb.RevokeRoleParams{Email: email, Role: role})
	})
}

func (s *Store) changeRole(ctx context.Context, action, email, role string, change func(*authdb.Queries) (authdb.User, error)) (changed bool, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx, q *authdb.Queries) error {
		changed = false
		if _, err := q.GetUserByEmail(ctx, email); errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		} else if err != nil {
			return err
		}
		u, err := change(q)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		changed = true
		return audit.Record(ctx, tx, audit.Event{Action: action, Target: audit.User(u.ID), Details: map[string]any{"role": role}})
	})
	if err != nil {
		return false, fmt.Errorf("%s: %w", action, err)
	}
	return changed, nil
}

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx, q *authdb.Queries) error) error {
	return postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(tx, s.q.WithTx(tx))
	})
}

func toUser(u authdb.User) User {
	return User{ID: u.ID, Email: u.Email, Roles: u.Roles, CreatedAt: u.CreatedAt}
}
