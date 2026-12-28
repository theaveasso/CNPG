package notification

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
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

func TestSMTPSend(t *testing.T) {
	t.Parallel()
	addr, received := newSMTPServer(t, "250 ok")
	s, err := NewSMTP(addr, "CNPG <no-reply@cnpg.example>", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	want := Email{ID: "event.user", To: "bob@example.com", Subject: "អ្នកទទួលបាន $3.00", Body: "$3.00 has arrived = សួស្តី"}
	if err := s.Send(ctx, want); err != nil {
		t.Fatalf("send: %v", err)
	}

	msg, err := mail.ReadMessage(strings.NewReader(<-received))
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != want.Subject {
		t.Errorf("subject = %q, %v; want %q", subject, err, want.Subject)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil || strings.TrimSpace(string(body)) != want.Body {
		t.Errorf("body = %q, %v; want %q", body, err, want.Body)
	}
	if got := msg.Header.Get("Message-ID"); got != "<event.user@cnpg.example>" {
		t.Errorf("message id = %q", got)
	}
}

func TestSMTPErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		reply    string
		to       string
		rejected bool
	}{
		{"no such mailbox", "550 no such user", "bob@example.com", true},
		{"mailbox busy", "450 try later", "bob@example.com", false},
		{"header injection", "250 ok", "bob@example.com\r\nBcc: eve@example.com", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			addr, _ := newSMTPServer(t, tt.reply)
			s, err := NewSMTP(addr, "no-reply@cnpg.example", "", "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err = s.Send(ctx, Email{ID: "1", To: tt.to, Subject: "hi", Body: "hi"})
			if err == nil || errors.Is(err, ErrRejected) != tt.rejected {
				t.Errorf("err = %v, want rejected = %v", err, tt.rejected)
			}
		})
	}
}
