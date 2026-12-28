package natsx_test

import (
	"io"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
)

var discard = slog.New(slog.DiscardHandler)

type proxy struct {
	net.Listener
	stalled atomic.Bool
	mu      sync.Mutex
	conns   []net.Conn
}

func newProxy(t *testing.T) *proxy {
	t.Helper()
	target, err := url.Parse(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{Listener: ln}
	t.Cleanup(p.cut)
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target.Host)
			if err != nil {
				client.Close()
				return
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			go p.copy(client, server)
			go p.copy(server, client)
		}
	}()
	return p
}

func (p *proxy) copy(to io.Writer, from io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if err != nil {
			return
		}
		if !p.stalled.Load() {
			to.Write(buf[:n])
		}
	}
}

func (p *proxy) cut() {
	p.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
}

func TestStopConsuming(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test")
	}
	tests := []struct {
		name    string
		breaks  func(*proxy, *nats.Conn)
		timeout time.Duration
		least   time.Duration
		most    time.Duration
	}{
		{"nats is up", func(*proxy, *nats.Conn) {}, 20 * time.Second, 0, 3 * time.Second},
		{"nats is down", func(p *proxy, nc *nats.Conn) {
			p.cut()
			for nc.IsConnected() {
				time.Sleep(10 * time.Millisecond)
			}
		}, 20 * time.Second, 0, 3 * time.Second},
		{"nats doesn't answer", func(p *proxy, _ *nats.Conn) { p.stalled.Store(true) }, 2 * time.Second, 2 * time.Second, 4 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newProxy(t)
			nc, err := natsx.Connect("nats://"+p.Addr().String(), "test", discard)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(nc.Close)
			js, err := jetstream.New(nc)
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			var handled atomic.Int32
			var consumers []jetstream.ConsumeContext
			prefix := strings.ReplaceAll(strings.ReplaceAll(tt.name, " ", "_"), "'", "")
			for _, stream := range []string{prefix + "_1", prefix + "_2"} {
				if err := natsx.EnsureStream(t.Context(), js, jetstream.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
					t.Fatal(err)
				}
				c, err := js.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{AckPolicy: jetstream.AckExplicitPolicy})
				if err != nil {
					t.Fatal(err)
				}
				cc, err := c.Consume(func(msg jetstream.Msg) {
					started <- struct{}{}
					time.Sleep(500 * time.Millisecond)
					handled.Add(1)
					msg.Ack()
				})
				if err != nil {
					t.Fatal(err)
				}
				consumers = append(consumers, cc)
				if _, err := js.Publish(t.Context(), stream, nil); err != nil {
					t.Fatal(err)
				}
				<-started
			}

			tt.breaks(p, nc)
			start := time.Now()
			natsx.StopConsuming(nc, tt.timeout, consumers...)
			if took := time.Since(start); took < tt.least || took > tt.most {
				t.Errorf("took %s, want %s to %s", took, tt.least, tt.most)
			}
			if n := handled.Load(); n != 2 {
				t.Errorf("%d messages were finished, want the 2 that had started", n)
			}
		})
	}
}

func TestConnectHidesThePassword(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"nats://me:SECRET%zz@localhost:4222", "nats://me:SECRET#x@localhost:4222"} {
		_, err := natsx.Connect(addr, "test", discard)
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "nats: the URL is not valid") {
			t.Errorf("%s: err = %v, want one about the URL without the password", addr, err)
		}
	}
}
