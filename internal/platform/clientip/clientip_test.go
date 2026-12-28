package clientip_test

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/clientip"
)

func TestClient(t *testing.T) {
	t.Parallel()
	proxies, err := clientip.ParseProxies("10.0.0.0/8, 192.0.2.7,2001:db8:1::/48")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		proxies clientip.Proxies
		remote  string
		headers []string
		want    string
	}{
		{"no proxy", proxies, "203.0.113.9:1234", nil, "203.0.113.9"},
		{"a client lies", proxies, "203.0.113.9:1234", []string{"198.51.100.1"}, "203.0.113.9"},
		{"nobody is trusted", nil, "10.0.0.5:1234", []string{"198.51.100.1"}, "10.0.0.5"},
		{"behind a proxy", proxies, "10.0.0.5:1234", []string{"203.0.113.9"}, "203.0.113.9"},
		{"behind a proxy, a client lies", proxies, "10.0.0.5:1234", []string{"198.51.100.1, 10.9.9.9, 203.0.113.9"}, "203.0.113.9"},
		{"lies in a header of its own", proxies, "10.0.0.5:1234", []string{"198.51.100.1", "203.0.113.9"}, "203.0.113.9"},
		{"two proxies", proxies, "10.0.0.5:1234", []string{"198.51.100.1, 203.0.113.9, 192.0.2.7"}, "203.0.113.9"},
		{"only proxies", proxies, "10.0.0.5:1234", []string{"10.0.0.6"}, "10.0.0.6"},
		{"a proxy without the header", proxies, "10.0.0.5:1234", nil, "10.0.0.5"},
		{"garbage", proxies, "10.0.0.5:1234", []string{"203.0.113.9, unknown"}, "10.0.0.5"},
		{"with a port", proxies, "10.0.0.5:1234", []string{"203.0.113.9:5678"}, "203.0.113.9"},
		{"IPv6", proxies, "[2001:db8:1::5]:1234", []string{"2001:db8:2::9"}, "2001:db8:2::9"},
		{"IPv4 in IPv6", proxies, "[::ffff:10.0.0.5]:1234", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.remote
			for _, h := range tt.headers {
				r.Header.Add(clientip.Header, h)
			}
			if got := tt.proxies.Client(r).String(); got != tt.want {
				t.Errorf("client = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParseProxiesRefuses(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"", "10.0.0.0/8,", "10.0.0.0/33", "localhost"} {
		if got, err := clientip.ParseProxies(list); err == nil {
			t.Errorf("%q: got %v, want an error", list, got)
		}
	}
}

func TestNetwork(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]string{
		"203.0.113.9":          "203.0.113.9",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
	} {
		if got := clientip.Network(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: got %s, want %s", addr, got, want)
		}
	}
}
