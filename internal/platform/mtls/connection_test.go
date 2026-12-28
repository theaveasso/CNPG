package mtls

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOldConnectionsAreClosed(t *testing.T) {
	t.Parallel()
	srv := (&Identity{}).HTTPServer("", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), slog.New(slog.DiscardHandler))
	fresh := srv.ConnContext(t.Context(), nil)
	for name, tt := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"new": {fresh, ""},
		"old": {context.WithValue(fresh, openedKey{}, time.Now().Add(-maxConnectionAge-time.Second)), "close"},
	} {
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil).WithContext(tt.ctx))
		if got := rr.Header().Get("Connection"); got != tt.want {
			t.Errorf("%s: Connection = %q, want %q", name, got, tt.want)
		}
	}
}
