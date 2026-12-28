package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/webhook/signature"
)

var postgresURL, natsURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		postgresURL = k.Postgres("webhook")
		natsURL = k.NATS()
	})
}

var (
	databases atomic.Int32
	discard   = slog.New(slog.DiscardHandler)
	completed = []string{transferevents.TransferCompleted}
)

type fixture struct {
	pool   *pgxpool.Pool
	svc    *Service
	worker *Worker
	fan    *FanOut
	owner  uuid.UUID
}

func newFixture(t *testing.T, opts WorkerOptions) *fixture {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	u, err := url.Parse(postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = fmt.Sprintf("/webhook_%d", databases.Add(1))
	pool, err := postgres.Open(t.Context(), postgres.Options{
		URL: u.String(), MaxConns: 10, Migrations: db.Migrations("webhook"), Migrate: true,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pool.Close)

	if opts.Schedule == nil {
		opts.Schedule = []time.Duration{0, 0}
	}
	if opts.Concurrency == 0 {
		opts.Concurrency = 20
	}
	if opts.PerEndpoint == 0 {
		opts.PerEndpoint = 4
	}
	if opts.DisableAfter == 0 {
		opts.DisableAfter = time.Hour
	}
	if opts.Retention == 0 {
		opts.Retention = 24 * time.Hour
	}
	guard := Guard{AllowPrivate: true}
	sealer := newTestSealer(t)
	worker := NewWorker(pool, NewClient(guard, 10*time.Second), sealer, discard, opts)
	return &fixture{
		pool:   pool,
		svc:    NewService(pool, sealer, worker.Wake, Options{Guard: guard, MaxEndpoints: 3, SecretOverlap: time.Hour}),
		worker: worker,
		fan:    NewFanOut(pool, worker.Wake, discard),
		owner:  uuid.New(),
	}
}

func newTestSealer(t *testing.T) *Sealer {
	t.Helper()
	sealer, err := NewSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return sealer
}

func (f *fixture) endpoint(t *testing.T, url string) (uuid.UUID, string) {
	t.Helper()
	e, secret, err := f.svc.CreateEndpoint(t.Context(), f.owner, url, completed)
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	return e.ID, secret
}

func eventJSON(t *testing.T, kind string, data any) []byte {
	t.Helper()
	evt, err := events.New(kind, uuid.New(), data)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (f *fixture) event(t *testing.T) {
	t.Helper()
	raw := eventJSON(t, transferevents.TransferCompleted, transferevents.Transfer{
		ID: uuid.New(), OwnerID: f.owner, Amount: 1500, Currency: "USD",
	})
	if _, err := f.fan.fanOut(t.Context(), raw); err != nil {
		t.Fatalf("fan out: %v", err)
	}
}

func (f *fixture) run(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.worker.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
}

func (f *fixture) sendDue(t *testing.T) int {
	t.Helper()
	due, err := f.worker.claim(t.Context(), 100)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	var wg sync.WaitGroup
	for _, d := range due {
		wg.Go(func() { f.worker.deliver(t.Context(), d) })
	}
	wg.Wait()
	return len(due)
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) log(t *testing.T, endpoint uuid.UUID) []Delivery {
	t.Helper()
	page, err := f.svc.Deliveries(t.Context(), f.owner, endpoint, "", "", MaxPageSize)
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	return page.Deliveries
}

func (f *fixture) show(t *testing.T, endpoint uuid.UUID) Endpoint {
	t.Helper()
	e, err := f.svc.Endpoint(t.Context(), f.owner, endpoint)
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	return e
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("still waiting for %s", what)
}

type message struct {
	header http.Header
	body   []byte
}

type receiver struct {
	*httptest.Server
	answer atomic.Int32
	mu     sync.Mutex
	got    []message
}

func newReceiver(t *testing.T, answer int) *receiver {
	t.Helper()
	r := &receiver{}
	r.answer.Store(int32(answer))
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, message{req.Header, body})
		r.mu.Unlock()
		w.WriteHeader(int(r.answer.Load()))
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) messages() []message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]message(nil), r.got...)
}

func (m message) verify(secrets ...string) error {
	return signature.Verify(m.header, m.body, time.Now(), secrets...)
}
