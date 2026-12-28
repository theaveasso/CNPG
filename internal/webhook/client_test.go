package webhook

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGuardAddresses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		addr string
		prod bool
		dev  bool
	}{
		{"public", "93.184.216.34", true, true},
		{"public IPv6", "2606:2800:220:1:248:1893:25c8:1946", true, true},
		{"loopback", "127.0.0.1", false, true},
		{"all of 127/8", "127.8.9.10", false, true},
		{"IPv6 loopback", "::1", false, true},
		{"private 10/8", "10.1.2.3", false, true},
		{"private 172.16/12", "172.31.255.255", false, true},
		{"next to 172.16/12", "172.32.0.1", true, true},
		{"private 192.168/16", "192.168.1.1", false, true},
		{"private IPv6", "fd12:3456::1", false, true},
		{"IPv4 in IPv6", "::ffff:10.0.0.1", false, true},
		{"cloud metadata", "169.254.169.254", false, false},
		{"cloud metadata in IPv6", "::ffff:169.254.169.254", false, false},
		{"AWS metadata over IPv6", "fd00:ec2::254", false, false},
		{"Alibaba metadata", "100.100.100.200", false, false},
		{"Azure host", "168.63.129.16", false, false},
		{"link-local IPv6", "fe80::1", false, false},
		{"link-local IPv6 with a zone", "fe80::1%eth0", false, false},
		{"unspecified", "0.0.0.0", false, false},
		{"unspecified IPv6", "::", false, false},
		{"broadcast", "255.255.255.255", false, false},
		{"multicast", "224.0.0.1", false, false},
		{"multicast IPv6", "ff02::1", false, false},
		{"loopback through NAT64", "64:ff9b::7f00:1", false, false},
		{"loopback through 6to4", "2002:7f00:1::", false, false},
		{"old IPv4-compatible loopback", "::127.0.0.1", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ip := netip.MustParseAddr(tt.addr)
			if got := (Guard{}).checkAddr(ip) == nil; got != tt.prod {
				t.Errorf("allowed = %v, want %v", got, tt.prod)
			}
			if got := (Guard{AllowPrivate: true}).checkAddr(ip) == nil; got != tt.dev {
				t.Errorf("allowed in development = %v, want %v", got, tt.dev)
			}
		})
	}
}

func TestGuardURLs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  string
		prod bool
		dev  bool
	}{
		{"https", "https://example.com/hooks", true, true},
		{"http", "http://example.com/hooks", false, true},
		{"private address", "https://10.0.0.1/", false, true},
		{"metadata address", "https://169.254.169.254/latest", false, false},
		{"IPv6 loopback", "https://[::1]/", false, true},
		{"password", "https://me:secret@example.com/", false, false},
		{"another scheme", "ftp://example.com/", false, false},
		{"no host", "https:///hooks", false, false},
		{"only a port", "https://:443/", false, false},
		{"relative", "/hooks", false, false},
		{"empty", "", false, false},
		{"too long", "https://example.com/" + strings.Repeat("a", maxURLLength), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := (Guard{}).checkURL(tt.url); (err == nil) != tt.prod {
				t.Errorf("error = %v, want allowed = %v", err, tt.prod)
			}
			if err := (Guard{AllowPrivate: true}).checkURL(tt.url); (err == nil) != tt.dev {
				t.Errorf("error in development = %v, want allowed = %v", err, tt.dev)
			}
		})
	}
}

func fakeDNS(t *testing.T, answer func() netip.Addr) *net.Resolver {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			end := 12
			for end < n && buf[end] != 0 {
				end += int(buf[end]) + 1
			}
			end += 5
			reply := append([]byte(nil), buf[:end]...)
			copy(reply[2:], []byte{0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0})
			if binary.BigEndian.Uint16(buf[end-4:]) == 1 {
				reply[7] = 1
				reply = append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
				ip := answer().As4()
				reply = append(reply, ip[:]...)
			}
			conn.WriteTo(reply, from)
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
}

func TestClientChecksTheResolvedAddress(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	loopback := netip.MustParseAddr("127.0.0.1")
	resolver := fakeDNS(t, func() netip.Addr { return loopback })

	allowed := newClient(Guard{AllowPrivate: true}, 5*time.Second, resolver)
	resp, err := allowed.Get("http://shop.example:" + port)
	if err != nil {
		t.Fatalf("with private addresses allowed: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("requests = %d, want 1: the fake DNS doesn't work", hits.Load())
	}

	guarded := newClient(Guard{}, 5*time.Second, resolver)
	for _, host := range []string{"shop.example", "localhost", "127.0.0.1"} {
		_, err := guarded.Get("http://" + net.JoinHostPort(host, port))
		if !errors.Is(err, errAddrRefused) {
			t.Errorf("%s: err = %v, want %v", host, err, errAddrRefused)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("a guarded request reached the private server")
	}
}

func TestClientChecksEveryConnection(t *testing.T) {
	t.Parallel()
	var hits, lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Connection", "close")
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	addrs := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}
	resolver := fakeDNS(t, func() netip.Addr { return addrs[min(lookups.Add(1)-1, 1)] })
	client := newClient(Guard{AllowPrivate: true}, 5*time.Second, resolver)

	resp, err := client.Get("http://rebind.example:" + port)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	resp.Body.Close()
	if _, err := client.Get("http://rebind.example:" + port); !errors.Is(err, errAddrRefused) {
		t.Errorf("after the name moved to the metadata service: err = %v, want %v", err, errAddrRefused)
	}
	if hits.Load() != 1 {
		t.Errorf("requests = %d, want 1", hits.Load())
	}
}

func TestClientIgnoresProxies(t *testing.T) {
	t.Parallel()
	transport, ok := NewClient(Guard{}, time.Second).Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Error("the client can use a proxy, which would connect to private addresses for it")
	}
}

func TestClientIgnoresRedirects(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	t.Cleanup(target.Close)
	srv := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	t.Cleanup(srv.Close)

	resp, err := NewClient(Guard{AllowPrivate: true}, 5*time.Second).Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || followed.Load() != 0 {
		t.Errorf("status = %d and %d followed, want 307 and 0", resp.StatusCode, followed.Load())
	}
}

func TestExplain(t *testing.T) {
	t.Parallel()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(slow.Close)
	selfSigned := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(selfSigned.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	tests := []struct {
		name    string
		url     string
		guard   Guard
		timeout time.Duration
		want    string
	}{
		{"refused address", slow.URL, Guard{}, 5 * time.Second, "refused: the host is not on a public address"},
		{"too slow", slow.URL, Guard{AllowPrivate: true}, 100 * time.Millisecond, "timed out"},
		{"nothing listens", closed.URL, Guard{AllowPrivate: true}, 5 * time.Second, "connection refused"},
		{"self-signed", selfSigned.URL, Guard{AllowPrivate: true}, 5 * time.Second, "the TLS certificate is not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewClient(tt.guard, tt.timeout).Get(tt.url)
			if err == nil {
				t.Fatal("err = nil")
			}
			got := explain(err)
			if !strings.HasPrefix(got, tt.want) {
				t.Errorf("explain(%v) = %q, want %q", err, got, tt.want)
			}
			if strings.Contains(got, "127.0.0.1") {
				t.Errorf("explain = %q, want no addresses", got)
			}
		})
	}

	dns := &net.DNSError{Err: "no such host", Name: "shop.example", Server: "10.0.0.2:53", IsNotFound: true}
	if got := explain(dns); got != "the host name does not resolve" {
		t.Errorf("explain(%v) = %q", dns, got)
	}
}
