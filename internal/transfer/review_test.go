package transfer

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
)

const risky = 100_000

func newReview(t *testing.T, w *fakeWallet) (*Service, Transfer) {
	t.Helper()
	svc := NewService(newTestPool(t), w, newSigner(t), testOptions(t))
	owner, req := uuid.New(), newRequest(risky)
	forget(t, svc.pool, owner)
	var tr Transfer
	for range 2 {
		var err error
		if tr, err = svc.Create(t.Context(), owner, "key-1", req); err != nil {
			t.Fatalf("create: %v", err)
		}
		if tr.Status != StatusInReview {
			t.Fatalf("transfer is %s, want in review", tr.Status)
		}
	}
	return svc, tr
}

func expire(t *testing.T, svc *Service, id uuid.UUID) {
	t.Helper()
	exec(t, svc.pool, `UPDATE transfers SET review_expires_at = now() - interval '1 second', locked_until = now() - interval '1 hour' WHERE id = $1`, id)
}

func TestReview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		approve bool
		status  Status
		code    string
		alice   int64
		bob     int64
	}{
		{"approved", true, StatusCompleted, "", 0, risky},
		{"rejected", false, StatusFailed, codeReviewRejected, risky, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newFakeWallet(risky)
			svc, tr := newReview(t, w)
			w.want(t, 0, 0)
			if n := countEvents(t, svc.pool, transferevents.TransferReviewRequired, tr.ID); n != 1 {
				t.Errorf("%d review events, want 1", n)
			}
			decision, findings, signals := screening(t, svc, tr.ID)
			if decision != "review" || len(findings) != 2 || findings[0].Rule != "large_amount" || findings[0].Numbers["amount"] != risky {
				t.Errorf("decision = %s, findings = %+v, want large_amount and new_recipient", decision, findings)
			}
			if signals.Amount != risky || signals.Recent.Count != 1 {
				t.Errorf("signals = %+v, want the numbers the rules saw", signals)
			}

			dana := uuid.New()
			verdict := Verdict{Approve: tt.approve, Reviewer: dana, Note: "called Alice"}
			for range 2 {
				r, err := svc.Decide(t.Context(), tr.ID.String(), verdict)
				if err != nil {
					t.Fatalf("decide: %v", err)
				}
				if r.Status != tt.status || r.FailureCode != tt.code {
					t.Errorf("transfer is %s %q, want %s %q", r.Status, r.FailureCode, tt.status, tt.code)
				}
				if len(r.Decisions) != 2 || *r.Decisions[1].DecidedBy != dana || r.Decisions[1].Note != "called Alice" {
					t.Errorf("decisions = %+v, want the screening and dana's verdict", r.Decisions)
				}
			}
			w.want(t, tt.alice, tt.bob)

			for _, late := range []Verdict{{!tt.approve, dana, "changed my mind"}, {tt.approve, uuid.New(), "me too"}} {
				if _, err := svc.Decide(t.Context(), tr.ID.String(), late); !errors.Is(err, ErrNotInReview) {
					t.Errorf("late verdict: err = %v, want ErrNotInReview", err)
				}
			}
		})
	}
}

func TestReviewRefuses(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(risky)
	svc, tr := newReview(t, w)
	expired, late := newReview(t, newFakeWallet(risky))
	expire(t, expired, late.ID)

	tests := []struct {
		name     string
		svc      *Service
		id       string
		reviewer uuid.UUID
		note     string
		want     error
	}{
		{"sender", svc, tr.ID.String(), tr.OwnerID, "it's fine", ErrOwnTransfer},
		{"receiver", svc, tr.ID.String(), w.bobID, "it's fine", ErrOwnTransfer},
		{"unknown transfer", svc, uuid.NewString(), uuid.New(), "it's fine", apperr.ErrNotFound},
		{"expired", expired, late.ID.String(), uuid.New(), "it's fine", ErrNotInReview},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.svc.Decide(t.Context(), tt.id, Verdict{true, tt.reviewer, tt.note}); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	for _, note := range []string{"", strings.Repeat("x", maxNoteLength+1)} {
		_, err := svc.Decide(t.Context(), tr.ID.String(), Verdict{true, uuid.New(), note})
		if _, ok := errors.AsType[*apperr.ValidationError](err); !ok {
			t.Errorf("note of %d characters: err = %v, want a validation error", len(note), err)
		}
	}
	w.want(t, 0, 0)
}

func TestReviewExpires(t *testing.T) {
	w := newFakeWallet(risky)
	svc, tr := newReview(t, w)
	if err := svc.recoverBatch(t.Context()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got := getTransfer(t, svc, tr.OwnerID); got.Status != StatusInReview {
		t.Fatalf("transfer is %s before the review expires, want in review", got.Status)
	}

	expire(t, svc, tr.ID)
	w.fault = fault{"release", true}
	if err := svc.recoverBatch(t.Context()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got := getTransfer(t, svc, tr.OwnerID); got.Status != StatusReleasing {
		t.Fatalf("transfer is %s while the wallet is down, want releasing", got.Status)
	}

	w.fault = fault{}
	exec(t, svc.pool, `UPDATE transfers SET locked_until = now() - interval '1 hour' WHERE id = $1`, tr.ID)
	for range 2 {
		if err := svc.recoverBatch(t.Context()); err != nil {
			t.Fatalf("recover: %v", err)
		}
	}
	r, err := svc.Review(t.Context(), tr.ID.String())
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if r.Status != StatusFailed || r.FailureCode != codeReviewExpired {
		t.Errorf("transfer is %s %q, want failed %q", r.Status, r.FailureCode, codeReviewExpired)
	}
	if len(r.Decisions) != 2 || r.Decisions[1].Decision != verdictExpire || r.Decisions[1].DecidedBy != nil {
		t.Errorf("decisions = %+v, want the screening and an expiry", r.Decisions)
	}
	if n := countEvents(t, svc.pool, transferevents.TransferFailed, tr.ID); n != 1 {
		t.Errorf("%d failed events, want 1", n)
	}
	w.want(t, risky, 0)
}

func TestVerdictSurvivesFault(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		fault   string
		approve bool
		between Status
		after   Status
		alice   int64
		bob     int64
	}{
		{"approved", "capture", true, StatusHeld, StatusCompleted, 0, risky},
		{"rejected", "release", false, StatusReleasing, StatusFailed, risky, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newFakeWallet(risky)
			svc, tr := newReview(t, w)
			w.fault = fault{tt.fault, false}
			r, err := svc.Decide(t.Context(), tr.ID.String(), Verdict{tt.approve, uuid.New(), "called Alice"})
			if err != nil || r.Status != tt.between {
				t.Fatalf("transfer is %s, %v; want %s", r.Status, err, tt.between)
			}
			w.fault = fault{}
			got, err := svc.resume(t.Context(), tr.ID)
			if err != nil || got.Status != tt.after {
				t.Fatalf("transfer is %s, %v; want %s", got.Status, err, tt.after)
			}
			w.want(t, tt.alice, tt.bob)
		})
	}
}

func TestVerdictsRace(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(risky)
	svc, tr := newReview(t, w)

	warm(t, svc.pool)
	var mu sync.Mutex
	won := 0
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			_, err := svc.Decide(t.Context(), tr.ID.String(), Verdict{i%2 == 0, uuid.New(), "me first"})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrNotInReview):
				t.Errorf("decide: %v", err)
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d verdicts counted, want 1", won)
	}
	if w.alice+w.bob != risky {
		t.Errorf("alice = %d, bob = %d, want the money in one place", w.alice, w.bob)
	}
}

func TestReviewAPI(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(risky)
	svc, tr := newReview(t, w)
	users := newSigner(t)
	dana := uuid.New()
	h := NewReviewHandler(svc, users.Verifier(), slog.New(slog.DiscardHandler))

	path := "/internal/transfers/" + tr.ID.String()
	tests := []struct {
		name   string
		user   uuid.UUID
		method string
		path   string
		body   string
		status int
		want   string
	}{
		{"no token", uuid.Nil, "GET", "/internal/reviews", "", 401, "unauthenticated"},
		{"ordinary user reads", uuid.New(), "GET", path, "", 403, "forbidden"},
		{"ordinary user lists", uuid.New(), "GET", "/internal/reviews", "", 403, "forbidden"},
		{"ordinary user approves", uuid.New(), "POST", path + "/approve", `{"note":"mine"}`, 403, "forbidden"},
		{"ordinary user rejects", uuid.New(), "POST", path + "/reject", `{"note":"mine"}`, 403, "forbidden"},
		{"through the gateway", dana, "POST", path + "/approve", `{"note":"called Alice"}`, 403, "forbidden"},
		{"reviewer approves their own", tr.OwnerID, "POST", path + "/approve", `{"note":"mine"}`, 403, "forbidden"},
		{"reviewer lists", dana, "GET", "/internal/reviews?limit=100", "", 200, `"rule":"large_amount"`},
		{"bad limit", dana, "GET", "/internal/reviews?limit=101", "", 422, "invalid_input"},
		{"no note", dana, "POST", path + "/approve", `{}`, 422, "invalid_input"},
		{"names someone else", dana, "POST", path + "/approve", `{"note":"ok","reviewer":"bob"}`, 400, "bad_request"},
		{"not a transfer", dana, "GET", "/internal/transfers/one", "", 404, "not_found"},
		{"reviewer approves", dana, "POST", path + "/approve", `{"note":"called Alice"}`, 200, `"status":"completed"`},
		{"reviewer reads", dana, "GET", path, "", 200, `"note":"called Alice"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			if tt.user != uuid.Nil {
				var roles []string
				if tt.user == dana || tt.user == tr.OwnerID {
					roles = []string{authn.RoleReviewer}
				}
				token, err := users.Sign(tt.user, time.Now(), roles...)
				if err != nil {
					t.Fatalf("sign: %v", err)
				}
				r.Header.Set("Authorization", "Bearer "+token)
			}
			peer := "ops"
			if tt.name == "through the gateway" {
				peer = "gateway"
			}
			r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{DNSNames: []string{peer}}}}}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, r)
			if rr.Code != tt.status || !strings.Contains(rr.Body.String(), tt.want) {
				t.Errorf("got %d %s, want %d with %s", rr.Code, rr.Body, tt.status, tt.want)
			}
			if rr.Code != http.StatusOK && strings.Contains(rr.Body.String(), "velocity") {
				t.Errorf("a refusal leaks the rules: %s", rr.Body)
			}
		})
	}
	w.want(t, 0, risky)

	var got string
	err := svc.pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws(' ', actor, action, client, details), E'\n') FROM audit_log WHERE target = $1`,
		"transfer:"+tr.ID.String()).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	if want := "user:" + dana.String() + ` transfer.approve 192.0.2.1 {"amount":100000,"currency":"USD","note":"called Alice"}`; got != want {
		t.Errorf("audit log:\ngot  %s\nwant %s", got, want)
	}
	if _, err := audit.Verify(t.Context(), svc.pool, audit.Head{}); err != nil {
		t.Error(err)
	}
}
