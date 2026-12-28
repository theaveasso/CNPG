package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

func newTestService(t *testing.T, refreshTTL time.Duration) *Service {
	t.Helper()
	return newLimitedService(t, refreshTTL, DefaultLoginLimits())
}

func newLimitedService(t *testing.T, refreshTTL time.Duration, limits LoginLimits) *Service {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	pool, err := postgres.NewPool(t.Context(), postgresURL, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	svc, err := NewService(NewStore(pool, limits), newSigner(t), refreshTTL)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc
}

func registerTestUser(t *testing.T, svc *Service) User {
	t.Helper()
	u, err := svc.Register(t.Context(), "user-"+uuid.NewString()+"@example.com", testPassword)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return u
}

func mustLogin(t *testing.T, svc *Service, u User) Tokens {
	t.Helper()
	tokens, err := svc.Login(t.Context(), u.Email, testPassword)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	return tokens
}

func mustRefresh(t *testing.T, svc *Service, token string) Tokens {
	t.Helper()
	tokens, err := svc.Refresh(t.Context(), token)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	return tokens
}

func wantRefreshRejected(t *testing.T, svc *Service, token string) {
	t.Helper()
	if _, err := svc.Refresh(t.Context(), token); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Errorf("refresh err = %v, want ErrInvalidRefreshToken", err)
	}
}

func TestRegister(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)

	if _, err := svc.Register(t.Context(), strings.ToUpper(u.Email), testPassword); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("same email in capitals: err = %v, want ErrEmailTaken", err)
	}

	_, err := svc.Register(t.Context(), "nope", "short")
	invalid, ok := errors.AsType[*apperr.ValidationError](err)
	if !ok || invalid.Fields["email"] == "" || invalid.Fields["password"] == "" {
		t.Errorf("bad input: err = %v, want problems for email and password", err)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)

	tests := []struct {
		name, email, password string
		err                   error
	}{
		{"right password", u.Email, testPassword, nil},
		{"email in capitals", strings.ToUpper(u.Email), testPassword, nil},
		{"wrong password", u.Email, "not the password", ErrInvalidCredentials},
		{"unknown email", "x" + u.Email, testPassword, ErrInvalidCredentials},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := svc.Login(t.Context(), tt.email, tt.password); !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
		})
	}
}

func TestRefreshReuseRevokesSession(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	phone, laptop := mustLogin(t, svc, u), mustLogin(t, svc, u)

	current := mustRefresh(t, svc, phone.Refresh)
	wantRefreshRejected(t, svc, phone.Refresh)
	wantRefreshRejected(t, svc, current.Refresh)
	mustRefresh(t, svc, laptop.Refresh)
}

func TestRefreshConcurrent(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	token := mustLogin(t, svc, registerTestUser(t, svc)).Refresh

	const n = 10
	errs := make(chan error, n)
	for range n {
		go func() {
			_, err := svc.Refresh(t.Context(), token)
			errs <- err
		}()
	}
	succeeded := 0
	for range n {
		err := <-errs
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrInvalidRefreshToken) {
			t.Errorf("err = %v, want ErrInvalidRefreshToken", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d refreshes succeeded, want exactly 1", succeeded)
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	tokens := mustRefresh(t, svc, mustLogin(t, svc, registerTestUser(t, svc)).Refresh)

	if err := svc.Logout(t.Context(), tokens.Refresh); err != nil {
		t.Fatalf("logout: %v", err)
	}
	wantRefreshRejected(t, svc, tokens.Refresh)
	if err := svc.Logout(t.Context(), "unknown"); err != nil {
		t.Errorf("logout with an unknown token: %v", err)
	}
}

func TestRefreshExpired(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, -time.Minute)
	wantRefreshRejected(t, svc, mustLogin(t, svc, registerTestUser(t, svc)).Refresh)
	wantRefreshRejected(t, svc, "unknown")
}
