package auth

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
)

func newTestAPI(t *testing.T, svc *Service) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	NewHandler(svc, svc.signer.Verifier()).Register(mux)
	return mux
}

func call(t *testing.T, h http.Handler, peer, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if peer != "" {
		r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{DNSNames: []string{peer}}}}}
	}
	r.Header.Set(clientip.Header, "203.0.113.7")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

func TestInternalUser(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	h := newTestAPI(t, svc)

	tests := []struct {
		name   string
		peer   string
		id     string
		status int
		email  string
	}{
		{"found", "notification", u.ID.String(), http.StatusOK, u.Email},
		{"unknown", "notification", uuid.NewString(), http.StatusNotFound, ""},
		{"not a UUID", "notification", "alice", http.StatusNotFound, ""},
		{"another service", "gateway", u.ID.String(), http.StatusForbidden, ""},
		{"no certificate", "", u.ID.String(), http.StatusForbidden, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rr := call(t, h, tt.peer, http.MethodGet, "/internal/users/"+tt.id, "")
			var got struct {
				Email string `json:"email"`
			}
			if err := json.NewDecoder(rr.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if rr.Code != tt.status || got.Email != tt.email {
				t.Errorf("got %d %q, want %d %q", rr.Code, got.Email, tt.status, tt.email)
			}
		})
	}
}

func TestPublicAPIOnlyForGateway(t *testing.T) {
	t.Parallel()
	h := newTestAPI(t, newTestService(t, time.Hour))
	for peer, want := range map[string]int{"gateway": 401, "notification": 403, "ops": 403, "": 403} {
		if rr := call(t, h, peer, "GET", "/v1/auth/me", ""); rr.Code != want {
			t.Errorf("%q: status = %d, want %d", peer, rr.Code, want)
		}
	}
	if rr := call(t, h, "gateway", "GET", "/v1/auth/else", ""); rr.Code != 404 {
		t.Errorf("unknown route: status = %d, want 404", rr.Code)
	}
}

func TestLoginRefusesNUL(t *testing.T) {
	t.Parallel()
	h := newTestAPI(t, newTestService(t, time.Hour))
	for _, path := range []string{"login", "register"} {
		if rr := call(t, h, "gateway", "POST", "/v1/auth/"+path, `{"email":"a\u0000b@example.com","password":"correct horse battery"}`); rr.Code != 400 {
			t.Errorf("%s: got %d %s, want 400", path, rr.Code, rr.Body)
		}
	}
}

func TestLoginAPIBlocks(t *testing.T) {
	t.Parallel()
	svc := newLimitedService(t, time.Hour, LoginLimits{Account: 2, Address: 100})
	h := newTestAPI(t, svc)
	u := registerTestUser(t, svc)

	var answers [2][]string
	for i, email := range []string{u.Email, "nobody-" + uuid.NewString() + "@example.com"} {
		for _, password := range []string{"wrong password 1", "wrong password 2", testPassword} {
			body, err := json.Marshal(credentials{Email: email, Password: password})
			if err != nil {
				t.Fatal(err)
			}
			rr := call(t, h, "gateway", "POST", "/v1/auth/login", string(body))
			text, _ := io.ReadAll(rr.Body)
			answers[i] = append(answers[i], http.StatusText(rr.Code)+" "+rr.Header().Get("Retry-After")+" "+string(text))
		}
	}
	for i, want := range []string{"Unauthorized  ", "Unauthorized  ", "Too Many Requests 30 "} {
		if !strings.HasPrefix(answers[0][i], want) {
			t.Errorf("answer %d = %s, want %s", i+1, answers[0][i], want)
		}
		if answers[0][i] != answers[1][i] {
			t.Errorf("answer %d shows which account exists:\n%s\n%s", i+1, answers[0][i], answers[1][i])
		}
	}
}
