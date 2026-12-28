package fx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSource struct {
	*httptest.Server
	calls atomic.Int32
	reply atomic.Value
}

func newFakeSource(t *testing.T, status int, body string) (*fakeSource, *HTTP) {
	t.Helper()
	s := &fakeSource{}
	s.set(status, body)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.calls.Add(1)
		s.reply.Load().(func(http.ResponseWriter))(w)
	}))
	t.Cleanup(s.Close)
	u, err := url.Parse(s.URL + "/latest?key=secret")
	if err != nil {
		t.Fatal(err)
	}
	return s, NewHTTP(u)
}

func (s *fakeSource) set(status int, body string) {
	s.reply.Store(func(w http.ResponseWriter) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

const goodRates = `{"base":"USD","as_of":"2026-01-02T03:04:05Z","rates":{"KHR":"4012.5","THB":31.25}}`

func TestHTTPRate(t *testing.T) {
	t.Parallel()
	_, h := newFakeSource(t, http.StatusOK, goodRates)
	tests := []struct {
		a, b  string
		price string
		quote string
	}{
		{"USD", "KHR", "4012.5", "KHR"},
		{"KHR", "USD", "4012.5", "KHR"},
		{"USD", "THB", "31.25", "THB"},
		{"USD", "EUR", "", ""},
		{"THB", "KHR", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.a+tt.b, func(t *testing.T) {
			rate, err := h.Rate(t.Context(), tt.a, tt.b)
			if tt.price == "" {
				if err == nil {
					t.Errorf("rate = %+v, want an error", rate)
				}
				return
			}
			if err != nil || rate.Mid.String() != tt.price || rate.Base != "USD" || rate.Quote != tt.quote {
				t.Fatalf("rate = %+v, %v; want USD/%s %s", rate, err, tt.quote, tt.price)
			}
			if got := rate.AsOf.Format(time.RFC3339); got != "2026-01-02T03:04:05Z" {
				t.Errorf("as of %s, want the time the source sent", got)
			}
		})
	}
}

func TestHTTPBadAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"error", http.StatusInternalServerError, goodRates},
		{"redirect", http.StatusFound, goodRates},
		{"not json", http.StatusOK, "<html>"},
		{"no time", http.StatusOK, `{"base":"USD","rates":{"KHR":"4012.5"}}`},
		{"no base", http.StatusOK, `{"as_of":"2026-01-02T03:04:05Z","rates":{"KHR":"4012.5"}}`},
		{"no rates", http.StatusOK, `{"base":"USD","as_of":"2026-01-02T03:04:05Z"}`},
		{"zero", http.StatusOK, strings.Replace(goodRates, "4012.5", "0", 1)},
		{"negative", http.StatusOK, strings.Replace(goodRates, "4012.5", "-1", 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, h := newFakeSource(t, tt.status, tt.body)
			if rate, err := h.Rate(t.Context(), "USD", "KHR"); err == nil {
				t.Errorf("rate = %+v, want an error", rate)
			}
		})
	}
}

func TestHTTPKeepsTheKeySecret(t *testing.T) {
	t.Parallel()
	s, h := newFakeSource(t, http.StatusOK, goodRates)
	s.Close()
	_, err := h.Rate(t.Context(), "USD", "KHR")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v, want one without the URL's key", err)
	}
	if strings.Contains(h.Name(), "secret") {
		t.Errorf("name = %q shows the key", h.Name())
	}
}

func TestHTTPAsksOnceForManyQuotes(t *testing.T) {
	t.Parallel()
	s, h := newFakeSource(t, http.StatusOK, goodRates)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := h.Rate(t.Context(), "USD", "KHR"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := s.calls.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestHTTPKeepsLastRatesWhileSourceIsDown(t *testing.T) {
	t.Parallel()
	s, h := newFakeSource(t, http.StatusOK, goodRates)
	now := time.Now()
	h.now = func() time.Time { return now }
	steps := []struct {
		name   string
		wait   time.Duration
		status int
		body   string
		price  string
		calls  int32
	}{
		{"first", 0, http.StatusOK, goodRates, "4012.5", 1},
		{"kept", refreshAfter - time.Second, http.StatusOK, goodRates, "4012.5", 1},
		{"source down", time.Second, http.StatusBadGateway, "", "4012.5", 2},
		{"no hurry to ask again", time.Second, http.StatusBadGateway, "", "4012.5", 2},
		{"back", retryAfter, http.StatusOK, strings.Replace(goodRates, "4012.5", "4020", 1), "4020", 3},
	}
	for _, step := range steps {
		now = now.Add(step.wait)
		s.set(step.status, step.body)
		rate, err := h.Rate(t.Context(), "USD", "KHR")
		if err != nil || rate.Mid.String() != step.price {
			t.Errorf("%s: rate = %s, %v; want %s", step.name, rate.Mid, err, step.price)
		}
		if n := s.calls.Load(); n != step.calls {
			t.Errorf("%s: %d requests, want %d", step.name, n, step.calls)
		}
	}
}
