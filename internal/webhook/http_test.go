package webhook

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/authn"
)

func TestHTTP(t *testing.T) {
	t.Parallel()
	f := newFixture(t, WorkerOptions{})
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authn.NewSigner(private, time.Hour).Sign(f.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(f.svc).Register(mux)
	h := authn.NewVerifier(public).Require(mux)

	r := newReceiver(t, 200)
	var endpoint, delivery, secrets string
	call := func(method, path, body, auth string) (int, map[string]any, string) {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/webhooks/"+strings.NewReplacer("{e}", endpoint, "{d}", delivery).Replace(path), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out map[string]any
		if w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s %s: %v in %q", method, path, err, w.Body)
			}
		}
		return w.Code, out, w.Body.String()
	}

	status, created, _ := call("POST", "endpoints", `{"url":"`+r.URL+`","event_types":["transfer.completed.v1"]}`, token)
	if status != 201 || !strings.HasPrefix(created["secret"].(string), "whsec_") || created["status"] != "enabled" {
		t.Fatalf("create = %d %v", status, created)
	}
	endpoint = created["id"].(string)
	secrets = created["secret"].(string)
	f.event(t)
	f.sendDue(t)
	_, log, _ := call("GET", "endpoints/{e}/deliveries", "", token)
	delivery = log["deliveries"].([]any)[0].(map[string]any)["id"].(string)

	const missing = "0195f1c2-7d3e-7a10-9c4b-2f6e8d1a0b37"
	tests := []struct {
		name, method, path, body, token string
		status                          int
		has                             string
	}{
		{"no token", "GET", "endpoints", "", "nope", 401, "unauthenticated"},
		{"bad URL", "POST", "endpoints", `{"url":"x","event_types":["y"]}`, token, 422, `"event_types"`},
		{"unknown field", "POST", "endpoints", `{"uri":"x"}`, token, 400, "bad_request"},
		{"list", "GET", "endpoints", "", token, 200, `"endpoints":[{`},
		{"get", "GET", "endpoints/{e}", "", token, 200, `"consecutive_failures":0`},
		{"get a missing one", "GET", "endpoints/" + missing, "", token, 404, "not_found"},
		{"get with a bad ID", "GET", "endpoints/abc", "", token, 404, "not_found"},
		{"change the types", "PATCH", "endpoints/{e}", `{"event_types":["transfer.failed.v1"]}`, token, 200, "transfer.failed.v1"},
		{"log", "GET", "endpoints/{e}/deliveries?limit=1", "", token, 200, `"last_attempt":{"status":200`},
		{"log with a bad limit", "GET", "endpoints/{e}/deliveries?limit=many", "", token, 422, `"limit"`},
		{"one delivery", "GET", "deliveries/{d}", "", token, 200, `"payload":{"id":`},
		{"replay", "POST", "deliveries/{d}/replay", "", token, 202, `"state":"pending"`},
		{"ping", "POST", "endpoints/{e}/ping", "", token, 202, `"state":"pending"`},
		{"enable", "POST", "endpoints/{e}/enable", "", token, 200, `"status":"enabled"`},
		{"rotate", "POST", "endpoints/{e}/rotate-secret", "", token, 200, `"secret":"whsec_`},
		{"rotate now", "POST", "endpoints/{e}/rotate-secret", `{"overlap_seconds":0}`, token, 200, `"secret":"whsec_`},
		{"rotate with a bad overlap", "POST", "endpoints/{e}/rotate-secret", `{"overlap_seconds":-1}`, token, 422, "overlap_seconds"},
		{"delete", "DELETE", "endpoints/{e}", "", token, 204, ""},
		{"delete again", "DELETE", "endpoints/{e}", "", token, 404, "not_found"},
		{"its log is gone", "GET", "deliveries/{d}", "", token, 404, "not_found"},
	}
	for _, tt := range tests {
		status, _, body := call(tt.method, tt.path, tt.body, tt.token)
		if status != tt.status || !strings.Contains(body, tt.has) {
			t.Errorf("%s: got %d %s, want %d with %s", tt.name, status, body, tt.status, tt.has)
		}
		if strings.Contains(body, secrets) || strings.Contains(body, "whsec_") != strings.Contains(tt.has, "whsec_") {
			t.Errorf("%s shows a secret: %s", tt.name, body)
		}
	}
}
