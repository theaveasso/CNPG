package gateway

import (
	"crypto/ed25519"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/authn"
)

func TestWebhooksAreForwarded(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, strings.Join([]string{r.Method, r.URL.String(), r.Header.Get("Authorization"), string(body)}, "|"))
	}))
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authn.NewSigner(private, time.Hour).Sign(uuid.New(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Config{
		Auth: Upstream{target, http.DefaultTransport}, Webhooks: Upstream{target, http.DefaultTransport}, Verifier: authn.NewVerifier(public),
		Redis: newTestRedis(t, "redis://127.0.0.1:1"), IPLimit: 1, UserLimit: 1, Logger: slog.New(slog.DiscardHandler),
	})

	tests := []struct {
		name, method, path, body, token string
		status                          int
	}{
		{"list", "GET", "/v1/webhooks/endpoints?limit=2", "", token, 202},
		{"change", "PATCH", "/v1/webhooks/endpoints/1", `{"url":"x"}`, token, 202},
		{"delete", "DELETE", "/v1/webhooks/endpoints/1", "", token, 202},
		{"without a token", "GET", "/v1/webhooks/endpoints", "", "", 401},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			r.Header.Set("Authorization", "Bearer "+tt.token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tt.status, w.Body)
			}
			want := strings.Join([]string{tt.method, tt.path, "Bearer " + tt.token, tt.body}, "|")
			if tt.status == 202 && w.Body.String() != want {
				t.Errorf("the service got %q, want %q", w.Body, want)
			}
		})
	}
}
