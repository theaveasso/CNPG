package auth

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/theaveasso/cnpg/internal/auth/authdb"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

const (
	firstBlock  = 30 * time.Second
	longest     = 15 * time.Minute
	forgetAfter = time.Hour

	kindAccount = "account"
	kindAddress = "address"
)

const (
	loginSucceeded = "succeeded"
	loginFailed    = "failed"
	loginBlocked   = "blocked"
)

var logins = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "auth_logins_total",
	Help: "Attempts to sign in, by result. Blocked ones came too soon after others that failed.",
}, []string{"result"})

func init() {
	for _, result := range []string{loginSucceeded, loginFailed, loginBlocked} {
		logins.WithLabelValues(result)
	}
}

// LoginLimits are how many times signing in can fail before the next try has to wait: 30
// seconds first, then twice as long after each failure, up to 15 minutes.
type LoginLimits struct {
	Account int // on one account, from anywhere
	Address int // from one address, on any account
}

func DefaultLoginLimits() LoginLimits {
	return LoginLimits{Account: 5, Address: 50}
}

func block(failures, limit int) time.Duration {
	if failures < limit {
		return 0
	}
	return min(firstBlock<<min(failures-limit, 10), longest)
}

// A BlockedError says how long to wait. It is the same for an account that doesn't exist.
type BlockedError struct {
	Wait time.Duration
}

func (e *BlockedError) Error() string {
	return fmt.Sprintf("too many failed sign-ins, try again in %s", e.Wait.Round(time.Second))
}

// attempt is one try to sign in.
type attempt struct {
	account []byte
	address []byte // nil if the address isn't known
	wait    time.Duration
}

// startAttempt counts the try as a failure before the password is checked. Many tries at once
// then get no more guesses than one after the other.
func (s *Store) startAttempt(ctx context.Context, email string, addr netip.Addr) (attempt, error) {
	var a attempt
	err := s.inTx(ctx, func(_ pgx.Tx, q *authdb.Queries) (err error) {
		a = attempt{}
		if addr.IsValid() {
			if a.address, err = a.count(ctx, q, kindAddress, clientip.Network(addr), s.limits.Address); err != nil {
				return err
			}
		}
		a.account, err = a.count(ctx, q, kindAccount, email, s.limits.Account)
		return err
	})
	return a, err
}

func (a *attempt) count(ctx context.Context, q *authdb.Queries, kind, name string, limit int) ([]byte, error) {
	row, err := q.LockAttempts(ctx, authdb.LockAttemptsParams{Kind: kind, Name: name, ForgetAfterSeconds: forgetAfter.Seconds()})
	if err != nil {
		return nil, fmt.Errorf("lock sign-in attempts: %w", err)
	}
	if row.BlockedSeconds > 0 {
		return nil, &BlockedError{Wait: time.Duration(math.Ceil(row.BlockedSeconds)) * time.Second}
	}
	failures := row.Failures + 1
	wait := block(int(failures), limit)
	a.wait = max(a.wait, wait)
	err = q.CountAttempt(ctx, authdb.CountAttemptParams{Kind: kind, Key: row.Key, Failures: failures, BlockSeconds: wait.Seconds()})
	if err != nil {
		return nil, fmt.Errorf("count sign-in attempt: %w", err)
	}
	return row.Key, nil
}

// attemptFailed records the failure. The email isn't in the record if no account has it:
// it could be a password, typed in the wrong field.
func (s *Store) attemptFailed(ctx context.Context, a attempt, user *User) error {
	e := audit.Event{Action: "login.failed", Details: map[string]any{}}
	if user != nil {
		e.Target = audit.User(user.ID)
	}
	if a.wait > 0 {
		e.Details["blocked_for"] = a.wait.String()
	}
	return postgres.InTxRetry(ctx, s.pool, func(tx pgx.Tx) error { return audit.Record(ctx, tx, e) })
}

// succeeded forgets the account's failures. The address only gets this try back, or
// someone with an account of their own could reset its count.
func (a attempt) succeeded(ctx context.Context, q *authdb.Queries) error {
	if a.address != nil {
		if err := q.ForgiveAttempt(ctx, a.address); err != nil {
			return fmt.Errorf("forgive sign-in attempt: %w", err)
		}
	}
	if err := q.ClearAttempts(ctx, a.account); err != nil {
		return fmt.Errorf("clear sign-in attempts: %w", err)
	}
	return nil
}

// ForgetAttempts deletes old rows until ctx ends. Every copy of the service can do it.
func (s *Store) ForgetAttempts(ctx context.Context) {
	const batch = 1000
	for {
		n, err := s.q.DeleteOldAttempts(ctx, authdb.DeleteOldAttemptsParams{OlderThanSeconds: forgetAfter.Seconds(), BatchSize: batch})
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "delete old sign-in attempts, will retry", "err", err)
		}
		if n == batch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
	}
}
