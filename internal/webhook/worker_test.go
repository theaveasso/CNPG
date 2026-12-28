package webhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
	"golang.org/x/sync/errgroup"
)

func TestDeliverRetriesThenGivesUp(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		fails  int
		state  string
		status int32
	}{
		{"works at once", 0, StateSucceeded, 200},
		{"works on the last try", 2, StateSucceeded, 200},
		{"never works", 100, StateFailed, 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, WorkerOptions{})
			r := newReceiver(t, 503)
			id, secret := f.endpoint(t, r.URL)
			f.event(t)

			attempts := 0
			for {
				if attempts == tt.fails {
					r.answer.Store(200)
				}
				if f.sendDue(t) == 0 {
					break
				}
				attempts++
			}
			if want := min(tt.fails+1, 3); attempts != want {
				t.Fatalf("attempts = %d, want %d", attempts, want)
			}
			log := f.log(t, id)
			if len(log) != 1 || log[0].State != tt.state || int(log[0].Attempts) != attempts || *log[0].LastAttempt.Status != tt.status {
				t.Fatalf("log = %+v, want one delivery that %s", log, tt.state)
			}
			got := r.messages()
			for i, m := range got {
				if err := m.verify(secret); err != nil {
					t.Errorf("attempt %d: %v", i+1, err)
				}
				if string(m.body) != string(got[0].body) || m.header.Get("Webhook-Id") != log[0].EventID.String() {
					t.Errorf("attempt %d has another body or ID", i+1)
				}
			}
			d, err := f.svc.Delivery(t.Context(), f.owner, log[0].ID)
			if err != nil || len(d.History) != attempts || !json.Valid(d.Payload) {
				t.Errorf("history = %d attempts, %v, want %d", len(d.History), err, attempts)
			}
		})
	}
}

func TestSlowEndpointDoesNotHoldUpOthers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Concurrency: 6, PerEndpoint: 2})
	var inFlight atomic.Int32
	var tooMany atomic.Bool
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		if n > 2 {
			tooMany.Store(true)
		}
		<-hold
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(release)
	slowID, _ := f.endpoint(t, slow.URL)
	for range 20 {
		f.event(t)
	}
	healthy := newReceiver(t, 200)
	healthyID, _ := f.endpoint(t, healthy.URL)

	f.run(t)
	eventually(t, "the slow endpoint to be busy", func() bool { return inFlight.Load() == 2 })
	for range 10 {
		f.event(t)
	}
	f.worker.Wake()
	eventually(t, "the healthy endpoint to get everything", func() bool { return len(healthy.messages()) == 10 })
	if n := inFlight.Load(); n != 2 {
		t.Errorf("the slow endpoint has %d in flight, want 2 still waiting", n)
	}
	release()

	done := func() bool {
		for _, d := range append(f.log(t, slowID), f.log(t, healthyID)...) {
			if d.State != StateSucceeded {
				return false
			}
		}
		return true
	}
	eventually(t, "every delivery to be done", done)
	if tooMany.Load() {
		t.Error("the slow endpoint had more than 2 at once")
	}
}

func TestFailingEndpointGetsOneAtATime(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Schedule: []time.Duration{time.Hour}})
	r := newReceiver(t, 500)
	f.endpoint(t, r.URL)
	for range 6 {
		f.event(t)
	}
	for i, want := range []int{4, 1, 1, 0} {
		if i == 2 {
			r.answer.Store(200)
		}
		if n := f.sendDue(t); n != want {
			t.Fatalf("round %d sent %d, want %d", i+1, n, want)
		}
	}
}

func TestWorkersShareTheQueue(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{PerEndpoint: 100})
	r := newReceiver(t, 200)
	f.endpoint(t, r.URL)
	for range 40 {
		f.event(t)
	}
	var g errgroup.Group
	for range 4 {
		g.Go(func() error {
			due, err := f.worker.claim(t.Context(), 15)
			for _, d := range due {
				f.worker.deliver(t.Context(), d)
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	f.sendDue(t)
	seen := map[string]int{}
	for _, m := range r.messages() {
		seen[m.header.Get("Webhook-Id")]++
	}
	if len(seen) != 40 || len(r.messages()) != 40 {
		t.Errorf("%d messages about %d events, want 40 about 40", len(r.messages()), len(seen))
	}
}

func TestLeaseBelongsToOneWorker(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	r := newReceiver(t, 200)
	id, _ := f.endpoint(t, r.URL)
	f.event(t)
	first, err := f.worker.claim(t.Context(), 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("claim = %d, %v, want 1", len(first), err)
	}
	if n := f.sendDue(t); n != 0 {
		t.Fatalf("another worker got %d, want 0 during the lease", n)
	}
	if err := f.svc.Replay(t.Context(), f.owner, first[0].ID); !errors.Is(err, apperr.ErrConflict) {
		t.Errorf("replay while it is being sent: err = %v, want a conflict", err)
	}

	f.exec(t, "UPDATE webhook_deliveries SET leased_until = now() - interval '1 second'")
	if n := f.sendDue(t); n != 1 {
		t.Fatalf("after the lease, another worker got %d, want 1", n)
	}
	o, err := f.worker.record(t.Context(), first[0], attempt{err: errors.New("late"), reason: "late"})
	if err != nil || o.result != "" {
		t.Errorf("the first worker saved %+v, %v, want nothing", o, err)
	}
	if d := f.log(t, id)[0]; d.State != StateSucceeded || d.Attempts != 1 {
		t.Errorf("delivery = %s after %d attempts, want succeeded after 1", d.State, d.Attempts)
	}
	if e := f.show(t, id); e.ConsecutiveFailures != 0 {
		t.Errorf("failures = %d, want 0", e.ConsecutiveFailures)
	}
}

func TestFailingEndpointIsDisabled(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Schedule: []time.Duration{0, 0, 0, 0, 0, 0, 0, 0}})
	r := newReceiver(t, 503)
	id, _ := f.endpoint(t, r.URL)
	f.event(t)

	for range minFailures {
		f.sendDue(t)
	}
	if e := f.show(t, id); e.DisabledAt != nil || e.ConsecutiveFailures != minFailures {
		t.Fatalf("after %d quick failures: %+v, want it enabled", minFailures, e)
	}
	f.exec(t, "UPDATE webhook_endpoints SET failing_since = now() - interval '61 minutes'")
	f.sendDue(t)
	e := f.show(t, id)
	if e.DisabledAt == nil || !strings.Contains(e.DisabledReason, "1h1m") || !strings.Contains(e.DisabledReason, "503 Service Unavailable") {
		t.Fatalf("after an hour of failures: disabled = %v because %q", e.DisabledAt, e.DisabledReason)
	}

	f.event(t)
	if n := f.sendDue(t); n != 0 {
		t.Errorf("sent %d to a disabled endpoint", n)
	}
	log := f.log(t, id)
	if len(log) != 2 || log[0].State != StatePending || log[1].State != StatePending {
		t.Fatalf("log = %+v, want two deliveries waiting", log)
	}
	if _, err := f.svc.Ping(t.Context(), f.owner, id); ruleCode(err) != "endpoint_disabled" {
		t.Errorf("ping: err = %v", err)
	}
	if err := f.svc.Replay(t.Context(), f.owner, log[0].ID); ruleCode(err) != "endpoint_disabled" {
		t.Errorf("replay: err = %v", err)
	}

	r.answer.Store(200)
	e, err := f.svc.EnableEndpoint(t.Context(), f.owner, id)
	if err != nil || e.DisabledAt != nil || e.DisabledReason != "" || e.ConsecutiveFailures != 0 {
		t.Fatalf("enable: %+v, %v", e, err)
	}
	if n := f.sendDue(t); n != 2 {
		t.Errorf("sent %d after enabling, want the 2 that waited", n)
	}
}

func TestOneSuccessClearsTheFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Schedule: make([]time.Duration, 20)})
	r := newReceiver(t, 500)
	id, _ := f.endpoint(t, r.URL)
	f.event(t)
	for range minFailures + 1 {
		f.sendDue(t)
	}
	f.exec(t, "UPDATE webhook_endpoints SET failing_since = now() - interval '2 hours'")
	r.answer.Store(200)
	f.sendDue(t)
	r.answer.Store(500)
	f.event(t)
	f.sendDue(t)
	if e := f.show(t, id); e.DisabledAt != nil || e.ConsecutiveFailures != 1 {
		t.Errorf("endpoint = %+v, want it enabled with one failure", e)
	}
}

func TestGoneDisablesAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	id, _ := f.endpoint(t, newReceiver(t, http.StatusGone).URL)
	f.event(t)
	f.sendDue(t)
	if e := f.show(t, id); e.DisabledReason != "the receiver answered 410 Gone" {
		t.Errorf("reason = %q", e.DisabledReason)
	}
}

func TestURLStaysOutOfTheLogs(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	var log bytes.Buffer
	f.worker.logger = slog.New(slog.NewTextHandler(&log, nil))
	closed := newReceiver(t, 200)
	closed.Close()
	f.endpoint(t, closed.URL+"/services/PATHSECRET?token=QUERYSECRET")
	f.event(t)
	due, err := f.worker.claim(t.Context(), 1)
	if err != nil || len(due) != 1 {
		t.Fatalf("claim = %d, %v, want 1", len(due), err)
	}
	broken := due[0]
	broken.Url += "%zz\x7f"
	for name, d := range map[string]webhookdb.ClaimDueRow{"nothing listens": due[0], "not a URL": broken} {
		if a := f.worker.send(t.Context(), d, []string{"whsec_AAAA"}); a.err == nil || strings.Contains(a.err.Error(), "SECRET") {
			t.Errorf("%s: err = %v, want one without the URL", name, a.err)
		}
	}
	f.worker.deliver(t.Context(), due[0])
	if got := log.String(); !strings.Contains(got, "webhook failed") || strings.Contains(got, "SECRET") {
		t.Errorf("log = %s, want the failure without the URL", got)
	}
}

func TestUserMetrics(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Schedule: make([]time.Duration, 20)})
	want := func(active, failing float64) {
		t.Helper()
		if a, b := postgres.QueryNumber(f.pool, activeUsersSQL), postgres.QueryNumber(f.pool, failingUsersSQL); a != active || b != failing {
			t.Errorf("%v active and %v failing users, want %v and %v", a, b, active, failing)
		}
	}
	works, broken := newReceiver(t, 200), newReceiver(t, 500)
	want(0, 0)

	id, _ := f.endpoint(t, broken.URL)
	if _, err := f.svc.Ping(t.Context(), f.owner, id); err != nil {
		t.Fatal(err)
	}
	f.sendDue(t)
	want(0, 0)

	f.endpoint(t, broken.URL+"/another")
	f.event(t)
	for range 5 {
		f.sendDue(t)
	}
	want(1, 1)

	f.owner = uuid.New()
	f.endpoint(t, broken.URL)
	f.endpoint(t, works.URL)
	f.event(t)
	f.sendDue(t)
	want(2, 1)

	f.exec(t, "UPDATE webhook_attempts SET attempted_at = now() - interval '11 minutes'")
	want(0, 0)
}

func TestPing(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		answer int
		state  string
	}{
		"works":            {200, StateSucceeded},
		"is never retried": {500, StateFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, WorkerOptions{})
			r := newReceiver(t, tt.answer)
			endpoint, secret := f.endpoint(t, r.URL)
			id, err := f.svc.Ping(t.Context(), f.owner, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			for f.sendDue(t) > 0 {
			}
			d, err := f.svc.Delivery(t.Context(), f.owner, id)
			if err != nil || d.State != tt.state || d.EventType != Ping || d.Attempts != 1 {
				t.Errorf("delivery = %s %s after %d attempts, %v", d.EventType, d.State, d.Attempts, err)
			}
			if got := r.messages(); len(got) != 1 || got[0].verify(secret) != nil || !strings.Contains(string(got[0].body), endpoint.String()) {
				t.Errorf("messages = %d, want one signed ping", len(got))
			}
		})
	}
}

func TestReplayKeepsTheIDAndTheHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Schedule: []time.Duration{}})
	r := newReceiver(t, 500)
	endpoint, _ := f.endpoint(t, r.URL)
	f.event(t)
	f.sendDue(t)
	r.answer.Store(200)
	id := f.log(t, endpoint)[0].ID
	for range 2 {
		if err := f.svc.Replay(t.Context(), f.owner, id); err != nil {
			t.Fatal(err)
		}
		f.sendDue(t)
	}
	d, err := f.svc.Delivery(t.Context(), f.owner, id)
	if err != nil || d.State != StateSucceeded || d.Attempts != 1 || len(d.History) != 3 {
		t.Errorf("delivery = %s with %d attempts in its history, %v, want succeeded with 3", d.State, len(d.History), err)
	}
	got := r.messages()
	if len(got) != 3 || got[0].header.Get("Webhook-Id") != got[2].header.Get("Webhook-Id") {
		t.Errorf("messages = %d, want 3 with the same ID", len(got))
	}
}

func TestPrivateAddressIsRefusedAndLogged(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	r := newReceiver(t, 200)
	id, _ := f.endpoint(t, r.URL)
	f.event(t)
	f.worker.client = NewClient(Guard{}, 5*time.Second)
	f.sendDue(t)

	d := f.log(t, id)[0]
	if len(r.messages()) != 0 || d.State != StatePending || d.LastAttempt.Status != nil || !strings.HasPrefix(d.LastAttempt.Error, "refused") {
		t.Errorf("delivery = %s %+v, want it refused", d.State, d.LastAttempt)
	}
}

func TestWrongKeyIsNotTheReceiversFault(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	id, _ := f.endpoint(t, newReceiver(t, 200).URL)
	f.event(t)
	f.exec(t, "UPDATE webhook_secrets SET sealed = '\\x01'")
	f.sendDue(t)
	if d := f.log(t, id)[0]; d.State != StatePending || d.Attempts != 0 {
		t.Errorf("delivery = %s after %d attempts, want pending after 0", d.State, d.Attempts)
	}
	if e := f.show(t, id); e.ConsecutiveFailures != 0 {
		t.Errorf("failures = %d, want 0", e.ConsecutiveFailures)
	}
}

func TestDeletedEndpointWhileSending(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	id, _ := f.endpoint(t, "https://shop.example")
	f.event(t)
	due, err := f.worker.claim(t.Context(), 1)
	if err != nil || len(due) != 1 {
		t.Fatalf("claim = %d, %v", len(due), err)
	}
	if err := f.svc.DeleteEndpoint(t.Context(), f.owner, id); err != nil {
		t.Fatal(err)
	}
	if o, err := f.worker.record(t.Context(), due[0], attempt{status: 200}); err != nil || o.result != "" {
		t.Errorf("record = %+v, %v, want nothing saved", o, err)
	}
}

func TestPruneDeletesOldDeliveries(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{Retention: time.Hour})
	id, _ := f.endpoint(t, newReceiver(t, 200).URL)
	f.event(t)
	f.sendDue(t)
	f.exec(t, "UPDATE webhook_deliveries SET created_at = now() - interval '2 hours'")
	f.event(t)
	n, err := f.worker.pruneOnce(t.Context())
	if log := f.log(t, id); err != nil || n != 1 || len(log) != 1 || log[0].State != StatePending {
		t.Errorf("deleted %d, %v, and %d left, want 1 and the new one", n, err, len(log))
	}
}

func TestLagCountsOnlyHealthyEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	f.endpoint(t, "https://shop.example")
	if got := postgres.QueryNumber(f.pool, lagSQL); got != 0 {
		t.Errorf("lag with nothing to send = %v, want 0", got)
	}
	f.event(t)
	f.exec(t, "UPDATE webhook_deliveries SET next_attempt_at = now() - interval '100 seconds'")
	if got := postgres.QueryNumber(f.pool, lagSQL); got < 100 || got > 130 {
		t.Errorf("lag = %v, want about 100", got)
	}
	if got := postgres.QueryNumber(f.pool, dueSQL); got != 1 {
		t.Errorf("%v deliveries due, want 1", got)
	}
	f.exec(t, "UPDATE webhook_endpoints SET consecutive_failures = 1, failing_since = now()")
	if got := postgres.QueryNumber(f.pool, lagSQL); got != 0 {
		t.Errorf("lag of a failing endpoint = %v, want 0", got)
	}
}
