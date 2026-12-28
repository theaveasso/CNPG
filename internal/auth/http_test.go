package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/authn"
)

func TestInternalUser(t *testing.T) {
	t.Parallel()
	svc := newTestService(t, time.Hour)
	u := registerTestUser(t, svc)
	mux := http.NewServeMux()
	NewHandler(svc, authn.NewVerifier(newSigner(t).PublicKey())).Register(mux)

	tests := []struct {
		name   string
		id     string
		status int
		email  string
	}{
		{"found", u.ID.String(), http.StatusOK, u.Email},
		{"unknown", uuid.NewString(), http.StatusNotFound, ""},
		{"not a UUID", "alice", http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/internal/users/"+tt.id, nil))
			var got struct {
				Email string `json:"email"`
			}
			if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if w.Code != tt.status || got.Email != tt.email {
				t.Errorf("got %d %q, want %d %q", w.Code, got.Email, tt.status, tt.email)
			}
		})
	}
}
