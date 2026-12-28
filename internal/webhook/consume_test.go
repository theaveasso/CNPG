package webhook

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
)

func TestConsume(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	nc, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	name := "TEST_" + rand.Text()
	cfg := jetstream.StreamConfig{Name: name, Subjects: []string{name}, Storage: jetstream.MemoryStorage}
	if _, err := js.CreateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { js.DeleteStream(context.Background(), name) })
	cc, err := f.fan.Consume(t.Context(), js, name, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cc.Stop)
	f.run(t)

	wants := newReceiver(t, 200)
	id, secret := f.endpoint(t, wants.URL)
	other := newReceiver(t, 200)
	if _, _, err := f.svc.CreateEndpoint(t.Context(), f.owner, other.URL, []string{transferevents.TransferFailed}); err != nil {
		t.Fatal(err)
	}

	mine := eventJSON(t, transferevents.TransferCompleted, transferevents.Transfer{ID: uuid.New(), OwnerID: f.owner, Amount: 1500})
	last := eventJSON(t, transferevents.TransferCompleted, transferevents.Transfer{ID: uuid.New(), OwnerID: f.owner, Amount: 2500})
	theirs := eventJSON(t, transferevents.TransferCompleted, transferevents.Transfer{ID: uuid.New(), OwnerID: uuid.New(), Amount: 3500})
	for _, data := range [][]byte{mine, []byte("not JSON"), mine, theirs, mine, last} {
		if _, err := js.Publish(t.Context(), name, data); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "both events", func() bool { return len(wants.messages()) >= 2 })
	eventually(t, "the log to be done", func() bool {
		log := f.log(t, id)
		return len(log) == 2 && log[0].State == StateSucceeded && log[1].State == StateSucceeded
	})
	if got := wants.messages(); len(got) != 2 || got[0].verify(secret) != nil {
		t.Errorf("messages = %d, want 2, signed", len(got))
	}
	if got := other.messages(); len(got) != 0 {
		t.Errorf("the endpoint for failures got %d messages, want 0", len(got))
	}
}
