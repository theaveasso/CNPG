package notification_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/notification"
	"github.com/theaveasso/cnpg/internal/platform/events"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
)

func newSMTPServer(t *testing.T, rcptReply string) (addr string, received <-chan string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { lis.Close() })
	messages := make(chan string, 1)
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		reply := func(s string) { fmt.Fprintf(conn, "%s\r\n", s) }
		reply("220 test")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "RCPT"):
				reply(rcptReply)
			case cmd == "DATA":
				reply("354 go on")
				var b strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				messages <- b.String()
				reply("250 saved")
			default:
				reply("250 ok")
			}
		}
	}()
	return lis.Addr().String(), messages
}

func isPermanent(err error) bool {
	_, ok := errors.AsType[*notification.PermanentError](err)
	return ok
}

func TestSMTPSend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		reply     string
		ok        bool
		permanent bool
	}{
		{"sent", "250 ok", true, false},
		{"no such mailbox", "550 no such user", false, true},
		{"mailbox busy", "450 try later", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			addr, received := newSMTPServer(t, tt.reply)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			m := notification.Message{EventID: uuid.New(), To: "bob@example.com", Subject: "You received 3.00 USD", Body: "Hello"}
			err := notification.SMTP{Addr: addr, From: "no-reply@cnpg.example"}.Send(ctx, m)
			if (err == nil) != tt.ok || isPermanent(err) != tt.permanent {
				t.Fatalf("err = %v, want ok = %v, permanent = %v", err, tt.ok, tt.permanent)
			}
			if !tt.ok {
				return
			}
			got := <-received
			for _, want := range []string{"To: bob@example.com", "Subject: You received 3.00 USD", "Message-ID: <" + m.EventID.String(), "Hello"} {
				if !strings.Contains(got, want) {
					t.Errorf("email has no %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestAuthUsers(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	tests := []struct {
		name      string
		status    int
		email     string
		permanent bool
	}{
		{"found", http.StatusOK, "alice@example.com", false},
		{"no such user", http.StatusNotFound, "", true},
		{"auth is broken", http.StatusInternalServerError, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/users/"+id.String() {
					t.Errorf("path = %s", r.URL.Path)
				}
				w.WriteHeader(tt.status)
				fmt.Fprintf(w, `{"email":%q}`, tt.email)
			}))
			defer srv.Close()
			email, err := notification.AuthUsers{BaseURL: srv.URL, Client: srv.Client()}.Email(t.Context(), id)
			if email != tt.email || (err == nil) != (tt.status == http.StatusOK) || isPermanent(err) != tt.permanent {
				t.Errorf("Email = %q, %v; want %q, permanent = %v", email, err, tt.email, tt.permanent)
			}
		})
	}
}

func TestNotifyMessages(t *testing.T) {
	t.Parallel()
	user := uuid.New()
	tests := []struct {
		name    string
		kind    string
		data    any
		subject string
		body    string
	}{
		{"sent", transferevents.TransferCompleted, transferevents.Transfer{OwnerID: user, Amount: 300, Currency: "USD"},
			"You sent 3.00 USD", "went through"},
		{"failed", transferevents.TransferFailed, transferevents.Transfer{OwnerID: user, Amount: 300, Currency: "USD", FailureCode: "insufficient_funds"},
			"Your transfer of 3.00 USD didn't go through", "insufficient funds"},
		{"received", walletevents.TransferCompleted, walletevents.Transfer{To: walletevents.Wallet{OwnerID: user, Currency: "KHR"}, Amount: 5},
			"You received 0.05 KHR", "ready to spend"},
		{"got a refund", walletevents.TransferCompleted, walletevents.Transfer{To: walletevents.Wallet{OwnerID: user, Currency: "USD"}, Amount: 300, RefundOf: &user},
			"You got 3.00 USD back", "refund of your transfer"},
		{"in review", transferevents.TransferReviewRequired, transferevents.Transfer{OwnerID: user, Amount: 150_000, Currency: "USD"},
			"We are checking your transfer of 1500.00 USD", "set aside"},
		{"review expired", transferevents.TransferFailed, transferevents.Transfer{OwnerID: user, Amount: 150_000, Currency: "USD", FailureCode: "review_expired"},
			"Your transfer of 1500.00 USD didn't go through", "review expired"},
		{"refunded", transferevents.TransferRefunded, transferevents.Transfer{OwnerID: user, Amount: 300, Currency: "USD", RefundOf: &user},
			"You refunded 3.00 USD", "back with the sender"},
		{"refund failed", transferevents.TransferFailed, transferevents.Transfer{OwnerID: user, Amount: 300, Currency: "USD", FailureCode: "insufficient_funds", RefundOf: &user},
			"Your refund of 3.00 USD didn't go through", "insufficient funds"},
		{"nobody cares", walletevents.WalletCreated, walletevents.Wallet{OwnerID: user}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sender := &fakeSender{}
			n, _ := newNotifier(t, sender)
			evt, err := events.New(tt.kind, uuid.New(), tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.Notify(t.Context(), evt); err != nil {
				t.Fatalf("notify: %v", err)
			}
			if tt.subject == "" {
				if sender.count() != 0 {
					t.Errorf("sent %+v, want nothing", sender.sent)
				}
				return
			}
			if sender.count() != 1 {
				t.Fatalf("sent %d emails, want 1", sender.count())
			}
			m := sender.sent[0]
			if m.UserID != user || m.To != user.String()+"@example.com" || m.Subject != tt.subject || !strings.Contains(m.Body, tt.body) {
				t.Errorf("sent %+v, want %q to %s", m, tt.subject, user)
			}

			evt.Data = json.RawMessage(`"broken"`)
			if err := n.Notify(t.Context(), evt); !isPermanent(err) {
				t.Errorf("broken event: err = %v, want a permanent error", err)
			}
		})
	}
}
