package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
)

const (
	maxEmailLength    = 254
	minPasswordLength = 12
	maxPasswordLength = 128
)

var ErrInvalidCredentials = fmt.Errorf("%w: invalid email or password", apperr.ErrUnauthenticated)

type Tokens struct {
	Access    string
	Refresh   string
	ExpiresIn time.Duration
}

type Service struct {
	store      *Store
	signer     *authn.Signer
	refreshTTL time.Duration
	dummyHash  string
}

func NewService(store *Store, signer *authn.Signer, refreshTTL time.Duration) (*Service, error) {
	dummyHash, err := hashPassword(context.Background(), rand.Text())
	if err != nil {
		return nil, fmt.Errorf("auth: dummy hash: %w", err)
	}
	return &Service{store: store, signer: signer, refreshTTL: refreshTTL, dummyHash: dummyHash}, nil
}

func (s *Service) Register(ctx context.Context, email, password string) (User, error) {
	var v apperr.ValidationError
	email = strings.TrimSpace(email)
	checkEmail(email, &v)
	checkPassword(password, &v)
	if err := v.Err(); err != nil {
		return User{}, err
	}

	hash, err := hashPassword(ctx, password)
	if err != nil {
		return User{}, fmt.Errorf("register: %w", err)
	}
	return s.store.CreateUser(ctx, email, hash)
}

func (s *Service) Login(ctx context.Context, email, password string) (Tokens, error) {
	userID, hash, err := s.store.GetCredentials(ctx, strings.TrimSpace(email))
	found := !errors.Is(err, ErrUserNotFound)
	if err != nil && found {
		return Tokens{}, fmt.Errorf("login: %w", err)
	}
	if !found {
		hash = s.dummyHash
	}

	match, err := verifyPassword(ctx, password, hash)
	if err != nil {
		return Tokens{}, fmt.Errorf("login: %w", err)
	}
	if !found || !match {
		return Tokens{}, ErrInvalidCredentials
	}

	now, refresh := time.Now(), newRefreshToken()
	if err := s.store.StartSession(ctx, userID, hashRefreshToken(refresh), now.Add(s.refreshTTL)); err != nil {
		return Tokens{}, fmt.Errorf("login: %w", err)
	}
	return s.tokens(userID, refresh, now)
}

func (s *Service) Refresh(ctx context.Context, token string) (Tokens, error) {
	now, refresh := time.Now(), newRefreshToken()
	userID, err := s.store.RotateSession(ctx, hashRefreshToken(token), hashRefreshToken(refresh), now.Add(s.refreshTTL))
	if errors.Is(err, ErrInvalidRefreshToken) {
		return Tokens{}, ErrInvalidRefreshToken
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("refresh: %w", err)
	}
	return s.tokens(userID, refresh, now)
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.EndSession(ctx, hashRefreshToken(token))
}

func (s *Service) User(ctx context.Context, id uuid.UUID) (User, error) {
	return s.store.GetUser(ctx, id)
}

func (s *Service) tokens(userID uuid.UUID, refresh string, now time.Time) (Tokens, error) {
	access, err := s.signer.Sign(userID, now)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{Access: access, Refresh: refresh, ExpiresIn: s.signer.TTL()}, nil
}

func checkEmail(email string, v *apperr.ValidationError) {
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > maxEmailLength {
		v.Add("email", "must be a valid email address")
	}
}

func checkPassword(password string, v *apperr.ValidationError) {
	if n := utf8.RuneCountInString(password); n < minPasswordLength || n > maxPasswordLength {
		v.Add("password", fmt.Sprintf("must be %d to %d characters", minPasswordLength, maxPasswordLength))
	}
}
