package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestObserveLabels(t *testing.T) {
	t.Parallel()
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }
	inner := http.NewServeMux()
	inner.HandleFunc("GET /v1/observed/{id}", ok)
	mux := http.NewServeMux()
	mux.Handle("/v1/", Routes(inner))
	mux.HandleFunc("GET /healthz", ok)
	h := Chain(Routes(mux), Observe())

	for _, r := range []struct{ method, path string }{
		{"GET", "/v1/observed/secret-1"},
		{"GET", "/v1/observed/secret-2"},
		{"MADEUP", "/nowhere/secret-3"},
		{"GET", "/healthz"},
	} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(r.method, r.path, nil))
	}

	w := httptest.NewRecorder()
	promhttp.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	got := w.Body.String()
	for _, want := range []string{
		`http_request_duration_seconds_count{code="418",method="GET",route="/v1/observed/{id}"} 2`,
		`http_request_duration_seconds_count{code="404",method="OTHER",route="unmatched"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics have no %s", want)
		}
	}
	for _, bad := range []string{"secret", "MADEUP", "healthz"} {
		if strings.Contains(got, bad) {
			t.Errorf("metrics contain %q", bad)
		}
	}
}
