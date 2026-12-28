package auth

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/theaveasso/cnpg/internal/auth/authdb"
	"github.com/theaveasso/cnpg/internal/auth/authevents"
	"github.com/theaveasso/cnpg/internal/platform/events"
)

func enqueueRegistered(ctx context.Context, q *authdb.Queries, u authdb.User) error {
	e, err := events.New(authevents.UserRegistered, u.ID, authevents.User{ID: u.ID, Email: u.Email})
	if err != nil {
		return err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event %s: %w", e.Type, err)
	}
	if err := q.InsertOutboxEvent(ctx, authdb.InsertOutboxEventParams{EventID: e.ID, Subject: e.Type, Payload: payload}); err != nil {
		return fmt.Errorf("insert outbox event %s: %w", e.Type, err)
	}
	return nil
}
