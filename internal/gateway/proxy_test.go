package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestProxiedAnswersDontMix(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 40 {
			io.WriteString(w, strings.Repeat(r.URL.Query().Get("c"), 1<<10))
			http.NewResponseController(w).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newProxy(Upstream{URL: target, Transport: srv.Client().Transport})
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			c := string(rune('a' + i%26))
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, httptest.NewRequest("GET", "/?c="+c, nil))
			if rec.Body.String() != strings.Repeat(c, 40<<10) {
				t.Errorf("the answer for %s has something else in it, or %d bytes", c, rec.Body.Len())
			}
		})
	}
	wg.Wait()
}

func BenchmarkProxy(b *testing.B) {
	for name, body := range map[string]string{
		"small": `{"id":"0b5c7a8e-4f5e-4d6c-9a62-2f7a1c3e9d10","email":"alice@example.com","roles":[]}`,
		"64KB":  strings.Repeat("2026-01-02T09:29:45Z,deposit,50.00,50.00,USD\n", 1400),
	} {
		b.Run(name, func(b *testing.B) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, body)
			}))
			defer srv.Close()
			target, err := url.Parse(srv.URL)
			if err != nil {
				b.Fatal(err)
			}
			proxy := newProxy(Upstream{URL: target, Transport: srv.Client().Transport})
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				proxy.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/auth/me", nil))
				if rec.Code != 200 || rec.Body.Len() != len(body) {
					b.Fatalf("got %d, %d bytes", rec.Code, rec.Body.Len())
				}
			}
		})
	}
}
