package webhook

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"golang.org/x/sync/errgroup"
)

func ruleCode(err error) string {
	if rule, ok := errors.AsType[*apperr.RuleError](err); ok {
		return rule.Code
	}
	return ""
}

func invalidFields(err error) string {
	if v, ok := errors.AsType[*apperr.ValidationError](err); ok {
		var fields []string
		for f := range v.Fields {
			fields = append(fields, f)
		}
		slices.Sort(fields)
		return strings.Join(fields, ",")
	}
	return ""
}

func TestCreateEndpointChecksInput(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	const url = "https://shop.example/hooks"
	tests := []struct {
		name   string
		url    string
		types  []string
		fields string
	}{
		{"valid", url, completed, ""},
		{"the same type twice", url, []string{TransferReceived, TransferReceived}, ""},
		{"no types", url, nil, "event_types"},
		{"unknown type", url, []string{transferevents.TransferCompleted, "transfer.*"}, "event_types"},
		{"a ping isn't something to ask for", url, []string{Ping}, "event_types"},
		{"metadata address", "http://169.254.169.254/", completed, "url"},
		{"everything wrong", "nope", nil, "event_types,url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, err := f.svc.CreateEndpoint(t.Context(), f.owner, tt.url, tt.types)
			if got := invalidFields(err); got != tt.fields || (err != nil) != (tt.fields != "") {
				t.Fatalf("err = %v, want problems with %q", err, tt.fields)
			}
			if err == nil && len(e.EventTypes) != 1 {
				t.Errorf("event types = %v, want one", e.EventTypes)
			}
		})
	}
}

func TestEndpointLimitUnderConcurrency(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	for range 10 {
		f.owner = uuid.New()
		var created, refused atomic.Int32
		var g errgroup.Group
		for range 12 {
			g.Go(func() error {
				_, _, err := f.svc.CreateEndpoint(t.Context(), f.owner, "https://shop.example", completed)
				switch {
				case err == nil:
					created.Add(1)
				case ruleCode(err) == "too_many_endpoints":
					refused.Add(1)
				default:
					return err
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			t.Fatal(err)
		}
		if created.Load() != 3 || refused.Load() != 9 {
			t.Fatalf("created = %d and refused = %d, want 3 and 9", created.Load(), refused.Load())
		}
	}

	other := uuid.New()
	if _, _, err := f.svc.CreateEndpoint(t.Context(), other, "https://shop.example", completed); err != nil {
		t.Errorf("another user: %v", err)
	}
	endpoints, err := f.svc.Endpoints(t.Context(), f.owner)
	if err != nil || len(endpoints) != 3 {
		t.Fatalf("endpoints = %d, %v, want 3", len(endpoints), err)
	}
	if err := f.svc.DeleteEndpoint(t.Context(), f.owner, endpoints[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.CreateEndpoint(t.Context(), f.owner, "https://shop.example", completed); err != nil {
		t.Errorf("after deleting one: %v", err)
	}
}

func TestSecretsAreSealed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	id, secret := f.endpoint(t, "https://shop.example")
	var sealed []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT sealed FROM webhook_secrets WHERE endpoint_id = $1", id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte(strings.TrimPrefix(secret, "whsec_"))) {
		t.Error("the database has the secret in plain text")
	}
	if err := f.svc.CheckKey(t.Context()); err != nil {
		t.Errorf("check with the right key: %v", err)
	}
	wrong, err := NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := NewService(f.pool, wrong, func() {}, Options{}).CheckKey(t.Context()); err == nil {
		t.Error("check with another key: err = nil")
	}
}

func TestRotateSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	r := newReceiver(t, 200)
	id, first := f.endpoint(t, r.URL)
	hour, now := time.Hour, time.Duration(0)

	send := func() message {
		t.Helper()
		f.event(t)
		if n := f.sendDue(t); n != 1 {
			t.Fatalf("sent %d, want 1", n)
		}
		got := r.messages()
		return got[len(got)-1]
	}
	check := func(when string, m message, secret string, ok bool) {
		t.Helper()
		if err := m.verify(secret); (err == nil) != ok {
			t.Errorf("%s: verify = %v, want ok = %v", when, err, ok)
		}
	}

	e, second, err := f.svc.RotateSecret(t.Context(), f.owner, id, &hour)
	if err != nil {
		t.Fatal(err)
	}
	if e.OldSecretExpiresAt == nil || time.Until(*e.OldSecretExpiresAt) < 59*time.Minute {
		t.Errorf("the old secret expires at %v, want in an hour", e.OldSecretExpiresAt)
	}
	m := send()
	check("during the overlap, the old secret", m, first, true)
	check("during the overlap, the new secret", m, second, true)

	f.exec(t, "UPDATE webhook_secrets SET expires_at = now() WHERE expires_at IS NOT NULL")
	m = send()
	check("after the overlap, the old secret", m, first, false)
	check("after the overlap, the new secret", m, second, true)

	_, third, err := f.svc.RotateSecret(t.Context(), f.owner, id, &now)
	if err != nil {
		t.Fatal(err)
	}
	m = send()
	check("without an overlap, the old secret", m, second, false)
	check("without an overlap, the new secret", m, third, true)
	if e := f.show(t, id); e.OldSecretExpiresAt != nil {
		t.Errorf("old secret expires at %v, want none", e.OldSecretExpiresAt)
	}
}

func TestRotateSecretLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	id, _ := f.endpoint(t, "https://shop.example")

	var rotated, refused atomic.Int32
	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			_, _, err := f.svc.RotateSecret(t.Context(), f.owner, id, nil)
			switch {
			case err == nil:
				rotated.Add(1)
			case ruleCode(err) == "too_many_secrets":
				refused.Add(1)
			default:
				return err
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if rotated.Load() != maxSecrets-1 || refused.Load() != 8-(maxSecrets-1) {
		t.Errorf("rotated = %d and refused = %d, want %d and %d", rotated.Load(), refused.Load(), maxSecrets-1, 8-(maxSecrets-1))
	}
	now, tooLong := time.Duration(0), MaxSecretOverlap+time.Second
	if _, _, err := f.svc.RotateSecret(t.Context(), f.owner, id, &now); err != nil {
		t.Errorf("rotating with no overlap: %v", err)
	}
	if _, _, err := f.svc.RotateSecret(t.Context(), f.owner, id, &tooLong); invalidFields(err) != "overlap_seconds" {
		t.Errorf("too long an overlap: err = %v", err)
	}
}

func TestDeliveriesPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{PerEndpoint: 10})
	r := newReceiver(t, 200)
	id, _ := f.endpoint(t, r.URL)
	for range 5 {
		f.event(t)
	}
	f.sendDue(t)
	f.exec(t, "UPDATE webhook_deliveries SET state = 'failed' WHERE id = (SELECT min(id::text)::uuid FROM webhook_deliveries)")

	page, err := f.svc.Deliveries(t.Context(), f.owner, id, "", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	f.event(t)
	var seen []string
	sizes := []int{len(page.Deliveries)}
	for {
		for _, d := range page.Deliveries {
			seen = append(seen, d.ID.String())
			if d.LastAttempt == nil || d.LastAttempt.Status == nil || *d.LastAttempt.Status != 200 {
				t.Errorf("last attempt of %s = %+v, want a 200", d.ID, d.LastAttempt)
			}
		}
		if page.NextCursor == "" {
			break
		}
		if page, err = f.svc.Deliveries(t.Context(), f.owner, id, "", page.NextCursor, 2); err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(page.Deliveries))
	}
	if !slices.Equal(sizes, []int{2, 2, 1}) {
		t.Errorf("page sizes = %v, want 2, 2, 1", sizes)
	}
	if !slices.IsSortedFunc(seen, func(a, b string) int { return strings.Compare(b, a) }) || len(slices.Compact(slices.Clone(seen))) != 5 {
		t.Errorf("deliveries = %v, want five different ones, newest first", seen)
	}

	for state, want := range map[string]int{StateFailed: 1, StateSucceeded: 4, StatePending: 1} {
		page, err := f.svc.Deliveries(t.Context(), f.owner, id, state, "", MaxPageSize)
		if err != nil || len(page.Deliveries) != want {
			t.Errorf("%s = %d, %v, want %d", state, len(page.Deliveries), err, want)
		}
	}

	bad := []struct{ state, cursor, fields string }{
		{"lost", "", "state"}, {"", "!", "cursor"}, {"", "AAAA", "cursor"},
	}
	for _, tt := range bad {
		if _, err := f.svc.Deliveries(t.Context(), f.owner, id, tt.state, tt.cursor, 10); invalidFields(err) != tt.fields {
			t.Errorf("state %q and cursor %q: err = %v, want a problem with %s", tt.state, tt.cursor, err, tt.fields)
		}
	}
	for _, limit := range []int{0, MaxPageSize + 1} {
		if _, err := f.svc.Deliveries(t.Context(), f.owner, id, "", "", limit); invalidFields(err) != "limit" {
			t.Errorf("limit %d: err = %v", limit, err)
		}
	}
}

func TestEndpointsArePrivate(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	r := newReceiver(t, 200)
	id, _ := f.endpoint(t, r.URL)
	f.event(t)
	delivery := f.log(t, id)[0].ID
	stranger, ctx := uuid.New(), t.Context()
	url := "https://evil.example"

	calls := map[string]func() error{
		"get":        func() error { _, err := f.svc.Endpoint(ctx, stranger, id); return err },
		"update":     func() error { _, err := f.svc.UpdateEndpoint(ctx, stranger, id, &url, nil); return err },
		"delete":     func() error { return f.svc.DeleteEndpoint(ctx, stranger, id) },
		"rotate":     func() error { _, _, err := f.svc.RotateSecret(ctx, stranger, id, nil); return err },
		"enable":     func() error { _, err := f.svc.EnableEndpoint(ctx, stranger, id); return err },
		"ping":       func() error { _, err := f.svc.Ping(ctx, stranger, id); return err },
		"deliveries": func() error { _, err := f.svc.Deliveries(ctx, stranger, id, "", "", 10); return err },
		"delivery":   func() error { _, err := f.svc.Delivery(ctx, stranger, delivery); return err },
		"replay":     func() error { return f.svc.Replay(ctx, stranger, delivery) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, apperr.ErrNotFound) {
			t.Errorf("%s by another user: err = %v, want not found", name, err)
		}
	}
	if e := f.show(t, id); e.Url != r.URL {
		t.Errorf("url = %s, want it unchanged", e.Url)
	}
}

func TestUpdateEndpoint(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	broken, works := newReceiver(t, 500), newReceiver(t, 200)
	id, secret := f.endpoint(t, broken.URL)
	f.event(t)
	f.sendDue(t)
	if e := f.show(t, id); e.ConsecutiveFailures != 1 || e.FailingSince == nil {
		t.Fatalf("after a failure: %+v", e)
	}

	e, err := f.svc.UpdateEndpoint(t.Context(), f.owner, id, nil, []string{TransferReceived})
	if err != nil || e.Url != broken.URL || !slices.Equal(e.EventTypes, []string{TransferReceived}) || e.ConsecutiveFailures != 1 {
		t.Errorf("new types: %+v, %v", e, err)
	}
	e, err = f.svc.UpdateEndpoint(t.Context(), f.owner, id, &works.URL, nil)
	if err != nil || e.Url != works.URL || len(e.EventTypes) != 1 || e.ConsecutiveFailures != 0 || e.FailingSince != nil {
		t.Errorf("new URL: %+v, %v", e, err)
	}
	f.sendDue(t)
	if got := works.messages(); len(got) != 1 || got[0].verify(secret) != nil {
		t.Errorf("the retry didn't reach the new URL with the same secret: %d messages", len(got))
	}
	for _, types := range [][]string{{}, {"nope"}} {
		if _, err := f.svc.UpdateEndpoint(t.Context(), f.owner, id, nil, types); invalidFields(err) != "event_types" {
			t.Errorf("types %v: err = %v", types, err)
		}
	}
}
