package authevents

import (
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	Stream = "AUTH"

	UserRegistered = "auth.user.registered.v1"
)

type User struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
}

func StreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:       Stream,
		Subjects:   []string{"auth.>"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     30 * 24 * time.Hour,
		MaxBytes:   1 << 30,
		Discard:    jetstream.DiscardOld,
		Duplicates: 10 * time.Minute,
	}
}
