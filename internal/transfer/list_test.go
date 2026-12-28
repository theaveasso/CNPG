package transfer

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
)

func TestList(t *testing.T) {
	t.Parallel()
	w := newFakeWallet(risky + 1000)
	svc := NewService(newTestPool(t), w, newSigner(t), testOptions(t))
	alice := uuid.New()
	var sent, completed []uuid.UUID
	for i, amount := range []int64{100, risky, 200, 1_000_000, 300} {
		tr, err := svc.Create(t.Context(), alice, fmt.Sprint("key-", i), newRequest(amount))
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		sent = append([]uuid.UUID{tr.ID}, sent...)
		if tr.Status == StatusCompleted {
			completed = append([]uuid.UUID{tr.ID}, completed...)
		}
	}
	exec(t, svc.pool, `UPDATE transfers SET created_at = date_trunc('second', created_at) WHERE owner_id = $1 AND amount < 1000`, alice)

	walk := func(user uuid.UUID, req ListRequest) (ids []uuid.UUID) {
		t.Helper()
		for {
			page, err := svc.List(t.Context(), user, req)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(page.Transfers) > req.Limit {
				t.Fatalf("%d transfers on a page of %d", len(page.Transfers), req.Limit)
			}
			for _, tr := range page.Transfers {
				ids = append(ids, tr.ID)
			}
			if req.Cursor = page.NextCursor; req.Cursor == "" {
				return ids
			}
		}
	}

	tests := []struct {
		name string
		user uuid.UUID
		req  ListRequest
		want []uuid.UUID
	}{
		{"sent", alice, ListRequest{Limit: 2}, sent},
		{"sent, one page", alice, ListRequest{Limit: 5}, sent},
		{"completed", alice, ListRequest{Limit: 1, Status: StatusCompleted}, completed},
		{"in review", alice, ListRequest{Limit: 1, Status: StatusInReview}, []uuid.UUID{sent[3]}},
		{"failed", alice, ListRequest{Limit: 1, Status: StatusFailed}, []uuid.UUID{sent[1]}},
		{"received", w.bobID, ListRequest{Limit: 2, Received: true}, completed},
		{"alice received nothing", alice, ListRequest{Limit: 2, Received: true}, nil},
		{"stranger", uuid.New(), ListRequest{Limit: 2}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := walk(tt.user, tt.req)
			slices.SortFunc(got, compare)
			want := slices.SortedFunc(slices.Values(tt.want), compare)
			if !slices.Equal(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}

	for name, req := range map[string]ListRequest{
		"limit":  {Limit: MaxPageSize + 1},
		"cursor": {Limit: 1, Cursor: "nonsense"},
		"status": {Limit: 1, Received: true, Status: StatusInReview},
	} {
		_, err := svc.List(t.Context(), alice, req)
		if invalid, ok := errors.AsType[*apperr.ValidationError](err); !ok || invalid.Fields[name] == "" {
			t.Errorf("err = %v, want a problem with %q", err, name)
		}
	}
}

func compare(a, b uuid.UUID) int {
	return slices.Compare(a[:], b[:])
}

func TestGet(t *testing.T) {
	t.Parallel()
	svc, w, paid := newPaid(t, 300)
	review, waiting := newReview(t, newFakeWallet(risky))

	tests := []struct {
		name string
		svc  *Service
		user uuid.UUID
		id   string
		want error
	}{
		{"sender", svc, paid.OwnerID, paid.ID.String(), nil},
		{"receiver", svc, w.bobID, paid.ID.String(), nil},
		{"stranger", svc, uuid.New(), paid.ID.String(), apperr.ErrNotFound},
		{"unknown", svc, paid.OwnerID, uuid.NewString(), apperr.ErrNotFound},
		{"not a uuid", svc, paid.OwnerID, "one", apperr.ErrNotFound},
		{"sender, in review", review, waiting.OwnerID, waiting.ID.String(), nil},
		{"receiver, in review", review, *waiting.ReceiverID, waiting.ID.String(), apperr.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.svc.Get(t.Context(), tt.user, tt.id); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
