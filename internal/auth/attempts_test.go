package auth

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
)

func from(t *testing.T, addr string) context.Context {
	t.Helper()
	return clientip.With(t.Context(), netip.MustParseAddr(addr))
}

func randomAddr() string {
	id := uuid.New()
	return netip.AddrFrom16(id).String()
}

func waitOver(t *testing.T, svc *Service) {
	t.Helper()
	if _, err := svc.store.pool.Exec(t.Context(), `UPDATE login_attempts SET blocked_until = now()`); err != nil {
		t.Fatal(err)
	}
}

func wantBlocked(t *testing.T, err error, wait time.Duration) {
	t.Helper()
	blocked, ok := errors.AsType[*BlockedError](err)
	if !ok || blocked.Wait > wait || blocked.Wait < wait-5*time.Second {
		t.Errorf("err = %v, want blocked for %s", err, wait)
	}
}

func TestBlock(t *testing.T) {
	t.Parallel()
	for failures, want := range map[int]time.Duration{
		0: 0, 4: 0, 5: 30 * time.Second, 6: time.Minute, 7: 2 * time.Minute, 9: 8 * time.Minute, 10: 15 * time.Minute, 5000: 15 * time.Minute,
	} {
		if got := block(failures, 5); got != want {
			t.Errorf("after %d failures: %s, want %s", failures, got, want)
		}
	}
}

func TestLoginBlocks(t *testing.T) {
	svc := newLimitedService(t, time.Hour, LoginLimits{Account: 3, Address: 6})
	alice, bob := registerTestUser(t, svc), registerTestUser(t, svc)
	home, attacker := randomAddr(), randomAddr()

	fail := func(addr, email string) {
		t.Helper()
		if _, err := svc.Login(from(t, addr), email, "not the password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("err = %v, want ErrInvalidCredentials", err)
		}
	}
	try := func(addr string, u User) error {
		_, err := svc.Login(from(t, addr), u.Email, testPassword)
		return err
	}

	fail(attacker, alice.Email)
	fail(attacker, strings.ToUpper(alice.Email))
	fail(attacker, " "+alice.Email+" ")
	wantBlocked(t, try(home, alice), 30*time.Second)
	if err := try(home, bob); err != nil {
		t.Errorf("bob: %v, want him unaffected", err)
	}
	waitOver(t, svc)
	fail(attacker, alice.Email)
	wantBlocked(t, try(home, alice), time.Minute)
	waitOver(t, svc)
	if err := try(home, alice); err != nil {
		t.Errorf("alice, after the wait: %v", err)
	}
	fail(home, alice.Email)
	if err := try(home, alice); err != nil {
		t.Errorf("alice, after one more failure: %v, want the count to start again", err)
	}

	fail(attacker, "a-"+alice.Email)
	if err := try(attacker, bob); err != nil {
		t.Errorf("the attacker's own account: %v", err)
	}
	fail(attacker, "b-"+alice.Email)
	wantBlocked(t, try(attacker, bob), 30*time.Second)
	next := netip.MustParseAddr(attacker).Next()
	wantBlocked(t, try(next.String(), bob), 30*time.Second)
	if err := try(home, bob); err != nil {
		t.Errorf("bob, from another address: %v", err)
	}
}

func TestManyGuessesAtOnce(t *testing.T) {
	svc := newLimitedService(t, time.Hour, LoginLimits{Account: 3, Address: 1000})
	u := registerTestUser(t, svc)
	var mu sync.Mutex
	var checked, blocked int
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := svc.Login(t.Context(), u.Email, "not the password")
			_, isBlocked := errors.AsType[*BlockedError](err)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isBlocked:
				blocked++
			case errors.Is(err, ErrInvalidCredentials):
				checked++
			default:
				t.Errorf("login: %v", err)
			}
		})
	}
	wg.Wait()
	if checked != 3 || blocked != 17 {
		t.Errorf("%d guesses checked and %d blocked, want 3 and 17", checked, blocked)
	}
}

func TestOldAttemptsAreForgotten(t *testing.T) {
	svc := newLimitedService(t, time.Hour, LoginLimits{Account: 2, Address: 100})
	u := registerTestUser(t, svc)
	fail := func() {
		t.Helper()
		if _, err := svc.Login(t.Context(), u.Email, "not the password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("err = %v, want ErrInvalidCredentials", err)
		}
	}
	age := func() {
		t.Helper()
		if _, err := svc.store.pool.Exec(t.Context(), `UPDATE login_attempts SET last_at = now() - interval '61 minutes'`); err != nil {
			t.Fatal(err)
		}
	}
	fail()
	age()
	fail()
	if _, err := svc.Login(t.Context(), u.Email, testPassword); err != nil {
		t.Errorf("a failure from an hour ago still counts: %v", err)
	}

	fail()
	age()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.store.ForgetAttempts(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for left := 1; left > 0; time.Sleep(20 * time.Millisecond) {
		if err := svc.store.pool.QueryRow(t.Context(), `SELECT count(*) FROM login_attempts WHERE last_at < now() - interval '1 hour'`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d old rows are still there", left)
		}
	}
	cancel()
	<-done
}

func TestRolesAreInTheToken(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	ctx := audit.AsOperator(t.Context())
	roles := func(tokens Tokens) []string {
		t.Helper()
		claims, err := svc.signer.Verifier().Verify(tokens.Access)
		if err != nil {
			t.Fatal(err)
		}
		return claims.Roles
	}

	tokens := mustLogin(t, svc, u)
	if got := roles(tokens); len(got) != 0 {
		t.Errorf("a new user has roles %v", got)
	}
	for _, want := range []bool{true, false} {
		if changed, err := svc.store.GrantRole(ctx, strings.ToUpper(u.Email), "reviewer"); err != nil || changed != want {
			t.Errorf("grant: %v, %v; want %v", changed, err, want)
		}
	}
	tokens = mustRefresh(t, svc, tokens.Refresh)
	if got := roles(tokens); !slices.Equal(got, []string{"reviewer"}) {
		t.Errorf("after the grant: %v, want reviewer", got)
	}
	for _, want := range []bool{true, false} {
		if changed, err := svc.store.RevokeRole(ctx, u.Email, "reviewer"); err != nil || changed != want {
			t.Errorf("revoke: %v, %v; want %v", changed, err, want)
		}
	}
	if got := roles(mustRefresh(t, svc, tokens.Refresh)); len(got) != 0 {
		t.Errorf("after it was taken away: %v", got)
	}

	if _, err := svc.store.GrantRole(ctx, "nobody@example.com", "reviewer"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown user: err = %v, want ErrUserNotFound", err)
	}
	if _, err := svc.store.GrantRole(ctx, u.Email, "admin"); err == nil {
		t.Error("a role that doesn't exist: no error")
	}
}

func TestAuditLog(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	const typed = "my password in the email field"
	addr := randomAddr()
	for _, email := range []string{u.Email, typed} {
		if _, err := svc.Login(from(t, addr), email, "not the password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("err = %v", err)
		}
	}
	first, second := mustLogin(t, svc, u), mustLogin(t, svc, u)
	mustRefresh(t, svc, first.Refresh)
	wantRefreshRejected(t, svc, first.Refresh)
	for range 2 {
		if err := svc.Logout(t.Context(), second.Refresh); err != nil {
			t.Fatal(err)
		}
	}

	var got string
	err := svc.store.pool.QueryRow(t.Context(), `SELECT string_agg(action, ' ' ORDER BY seq) FROM audit_log WHERE target = $1`, audit.User(u.ID)).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	want := "user.registered login.failed login.succeeded login.succeeded session.token_reused session.ended"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	var unknown, leaks int
	err = svc.store.pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE client = $1 AND target = ''), count(*) FILTER (WHERE a::text LIKE '%' || $2 || '%' OR a::text LIKE '%' || $3 || '%') FROM audit_log a`,
		addr, typed, u.Email).Scan(&unknown, &leaks)
	if err != nil {
		t.Fatal(err)
	}
	if unknown != 1 || leaks != 0 {
		t.Errorf("%d records about an unknown account and %d with an email or password, want 1 and 0", unknown, leaks)
	}
	if _, err := audit.Verify(t.Context(), svc.store.pool, audit.Head{}); err != nil {
		t.Error(err)
	}
}
