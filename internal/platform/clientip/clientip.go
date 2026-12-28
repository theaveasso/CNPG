// Package clientip finds the address of the client a request came from, for limits, logs and
// the audit log.
package clientip

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/theaveasso/cnpg/internal/platform/logging"
)

const Header = "X-Forwarded-For"

type key struct{}

// From is the client's address. It is not valid outside a request, or without a Middleware.
func From(ctx context.Context) netip.Addr {
	addr, _ := ctx.Value(key{}).(netip.Addr)
	return addr
}

func With(ctx context.Context, addr netip.Addr) context.Context {
	ctx = context.WithValue(ctx, key{}, addr)
	return logging.With(ctx, slog.String("client", addr.String()))
}

// Network is what one client can easily move around in: its address, or for IPv6 its /64.
func Network(addr netip.Addr) string {
	if !addr.Is6() {
		return addr.String()
	}
	p, _ := addr.Prefix(64)
	return p.String()
}

// Proxies are the networks of the proxies that stand in front of us.
type Proxies []netip.Prefix

// ParseProxies reads a list like 10.0.0.0/8, 192.0.2.7.
func ParseProxies(list string) (Proxies, error) {
	var out Proxies
	for s := range strings.SplitSeq(list, ",") {
		s = strings.TrimSpace(s)
		if addr, err := netip.ParseAddr(s); err == nil {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or a network", s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func (p Proxies) contain(addr netip.Addr) bool {
	return slices.ContainsFunc(p, func(n netip.Prefix) bool { return n.Contains(addr) })
}

// Client reads X-Forwarded-For only when a trusted proxy sent the request. Each proxy adds
// the address it got the request from at the end, and the client can put anything in front.
// So it reads from the end, and stops at the first address that isn't a proxy of ours.
func (p Proxies) Client(r *http.Request) netip.Addr {
	client := remote(r)
	hops := strings.Split(strings.Join(r.Header.Values(Header), ","), ",")
	for _, hop := range slices.Backward(hops) {
		if !p.contain(client) {
			break
		}
		addr, err := parseHop(hop)
		if err != nil {
			break
		}
		client = addr
	}
	return client
}

// Direct is for an API nobody forwards to: the client is whoever is connected.
func Direct(next http.Handler) http.Handler { return Proxies(nil).Middleware(next) }

func (p Proxies) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(With(r.Context(), p.Client(r))))
	})
}

// FromGateway believes the address the gateway sent. It must come after mtls.Allow, so nobody
// else can send one.
func FromGateway(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr, err := parseHop(r.Header.Get(Header))
		if err != nil {
			addr = remote(r)
		}
		next.ServeHTTP(w, r.WithContext(With(r.Context(), addr)))
	})
}

func remote(r *http.Request) netip.Addr {
	addr, _ := parseHop(r.RemoteAddr)
	return addr
}

// parseHop reads an address, with or without a port.
func parseHop(s string) (netip.Addr, error) {
	s = strings.TrimSpace(s)
	addr, err := netip.ParseAddr(s)
	if err != nil {
		var ap netip.AddrPort
		if ap, err = netip.ParseAddrPort(s); err != nil {
			return netip.Addr{}, err
		}
		addr = ap.Addr()
	}
	return addr.Unmap().WithZone(""), nil
}
