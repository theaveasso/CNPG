package webhook

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"syscall"
	"time"
)

const maxURLLength = 2048

// What Windows answers instead of syscall.ECONNREFUSED.
const wsaConnRefused = syscall.Errno(10061)

var errAddrRefused = errors.New("address refused")

// The special-purpose ranges of RFC 6890, and what cloud providers serve credentials from.
// In IPv6 only 2000::/3 is public, so anything outside it is refused without a list.
var (
	reserved = prefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"168.63.129.16/32", // Azure's host, on a public address
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	)
	publicIPv6 = netip.MustParsePrefix("2000::/3")

	// What the development setting opens up: this computer and its network. Link-local
	// addresses and metadata services stay refused.
	local = prefixes(
		"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7",
	)
	metadata = prefixes("fd00:ec2::/32")
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func contains(list []netip.Prefix, ip netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// A Guard decides which addresses webhooks may go to.
type Guard struct {
	AllowPrivate bool // local development only
}

func (g Guard) checkAddr(ip netip.Addr) error {
	ip = ip.Unmap().WithZone("")
	if g.AllowPrivate && contains(local, ip) && !contains(metadata, ip) {
		return nil
	}
	if contains(reserved, ip) || ip.Is6() && !publicIPv6.Contains(ip) {
		return fmt.Errorf("%w: %s is not a public address", errAddrRefused, ip)
	}
	return nil
}

func (g Guard) checkURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case len(raw) > maxURLLength:
		return fmt.Errorf("must be at most %d bytes", maxURLLength)
	case err != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http":
		return errors.New("must be an absolute https URL")
	case u.Scheme != "https" && !g.AllowPrivate:
		return errors.New("must be https")
	case u.User != nil:
		return errors.New("must not contain a username or password")
	}
	// A name is checked when it is resolved, on every connection.
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && g.checkAddr(ip) != nil {
		return errors.New("must be a public address")
	}
	return nil
}

// NewClient returns the client for deliveries. The guard looks at the address of each
// connection, after DNS, so a name that resolves to a private address is refused even if
// it was public a moment ago.
func NewClient(guard Guard, timeout time.Duration) *http.Client {
	return newClient(guard, timeout, nil)
}

func newClient(guard Guard, timeout time.Duration, resolver *net.Resolver) *http.Client {
	dialer := &net.Dialer{
		Timeout:  5 * time.Second,
		Resolver: resolver,
		Control: func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			return guard.checkAddr(addr.Addr())
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// A proxy would connect for us, unchecked.
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			MaxIdleConns:           100,
			IdleConnTimeout:        time.Minute,
			MaxResponseHeaderBytes: 16 << 10,
			DisableCompression:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// explain says what went wrong in words for the endpoint's owner. The error itself can
// name our DNS servers and addresses, so it goes only to the logs.
func explain(err error) string {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var netErr net.Error
	switch {
	case errors.Is(err, errAddrRefused):
		return "refused: the host is not on a public address"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "the host name does not resolve"
	case errors.As(err, &certErr):
		return "the TLS certificate is not valid: " + certErr.Err.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, wsaConnRefused):
		return "connection refused"
	default:
		return "could not connect, or the connection broke"
	}
}
