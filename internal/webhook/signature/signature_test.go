package signature_test

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/webhook/signature"
)

var body = []byte(`{"type":"transfer.completed.v1","data":{"amount":1500}}`)

func signed(t *testing.T, at time.Time, secrets ...string) http.Header {
	t.Helper()
	h := http.Header{}
	if err := signature.Sign(h, "evt_1", at, body, secrets...); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return h
}

func with(h http.Header, key, value string) http.Header {
	h.Set(key, value)
	return h
}

func TestVerify(t *testing.T) {
	t.Parallel()
	now := time.Now()
	secret, old, other := signature.NewSecret(), signature.NewSecret(), signature.NewSecret()
	const id, timestamp = signature.HeaderID, signature.HeaderTimestamp

	tests := []struct {
		name    string
		header  http.Header
		body    []byte
		secrets []string
		want    error
	}{
		{"valid", signed(t, now, secret), body, []string{secret}, nil},
		{"both secrets sign, receiver has the new one", signed(t, now, secret, old), body, []string{secret}, nil},
		{"both secrets sign, receiver has the old one", signed(t, now, secret, old), body, []string{old}, nil},
		{"receiver accepts two secrets", signed(t, now, secret), body, []string{other, secret}, nil},
		{"tampered body", signed(t, now, secret), []byte(`{"data":{"amount":9999}}`), []string{secret}, signature.ErrNoMatch},
		{"wrong secret", signed(t, now, other), body, []string{secret}, signature.ErrNoMatch},
		{"another ID", with(signed(t, now, secret), id, "evt_2"), body, []string{secret}, signature.ErrNoMatch},
		{"ten minutes old", signed(t, now.Add(-10*time.Minute), secret), body, []string{secret}, signature.ErrTimestamp},
		{"from the future", signed(t, now.Add(10*time.Minute), secret), body, []string{secret}, signature.ErrTimestamp},
		{"old, with a new timestamp", with(signed(t, now.Add(-time.Hour), secret), timestamp, strconv.FormatInt(now.Unix(), 10)),
			body, []string{secret}, signature.ErrNoMatch},
		{"timestamp is not a number", with(signed(t, now, secret), timestamp, "now"), body, []string{secret}, signature.ErrTimestamp},
		{"no headers", http.Header{}, body, []string{secret}, signature.ErrMissingHeaders},
		{"no secret", signed(t, now, secret), body, nil, signature.ErrInvalidSecret},
		{"empty secret", signed(t, now, secret), body, []string{""}, signature.ErrInvalidSecret},
		{"short secret", signed(t, now, secret), body, []string{"whsec_c2hvcnQ="}, signature.ErrInvalidSecret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := signature.Verify(tt.header, tt.body, now, tt.secrets...); !errors.Is(err, tt.want) {
				t.Errorf("verify = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestStandardWebhooksExample(t *testing.T) {
	t.Parallel()
	h := http.Header{}
	err := signature.Sign(h, "msg_p5jXN8AQM9LWM0D4loKWxJek", time.Unix(1614265330, 0),
		[]byte(`{"test": 2432232314}`), "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	const want = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	if got := h.Get(signature.HeaderSignature); got != want {
		t.Errorf("signature = %s, want %s", got, want)
	}
}

func TestNewSecret(t *testing.T) {
	t.Parallel()
	a, b := signature.NewSecret(), signature.NewSecret()
	if a == b || !strings.HasPrefix(a, "whsec_") {
		t.Errorf("secrets = %q and %q, want two different ones starting with whsec_", a, b)
	}
}
