package notification

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/notification/notificationdb"
)

const (
	pollInterval = time.Second
	sendTimeout  = 10 * time.Second
	saveTimeout  = 5 * time.Second
	maxAttempts  = 50
)

var ErrRejected = errors.New("mail server rejected the email")

type Mailer interface {
	Send(ctx context.Context, e Email) error
}

type Email struct {
	ID      string
	To      string
	Subject string
	Body    string
}

func (s *Service) SendEmails(ctx context.Context) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		found, err := s.sendNext(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "send emails", "err", err)
		}
		if found && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) sendNext(ctx context.Context) (found bool, err error) {
	row, err := s.q.ClaimEmail(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim email: %w", err)
	}

	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	sendErr := s.mailer.Send(sendCtx, Email{
		ID:      fmt.Sprintf("%s.%s", row.EventID, row.UserID),
		To:      row.Recipient,
		Subject: row.Subject,
		Body:    row.Body,
	})
	cancel()

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if sendErr == nil {
		if err := s.q.MarkSent(saveCtx, row.ID); err != nil {
			return true, fmt.Errorf("mark email %d sent: %w", row.ID, err)
		}
		return true, nil
	}

	status := notificationdb.EmailStatusPending
	if errors.Is(sendErr, ErrRejected) || row.Attempts >= maxAttempts {
		status = notificationdb.EmailStatusFailed
	}
	slog.WarnContext(ctx, "email not sent", "id", row.ID, "attempt", row.Attempts, "status", status, "err", sendErr)
	if err := s.q.MarkError(saveCtx, notificationdb.MarkErrorParams{ID: row.ID, Status: status, LastError: sendErr.Error()}); err != nil {
		return true, fmt.Errorf("save error of email %d: %w", row.ID, err)
	}
	return true, nil
}
