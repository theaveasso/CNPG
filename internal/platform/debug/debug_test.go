package debug_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/debug"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
	"github.com/theaveasso/cnpg/internal/platform/mtls/devca"
)

func TestOnlyOpsGetsTheProfiler(t *testing.T) {
	t.Parallel()
	ca, err := devca.New(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	identity := func(name string) *mtls.Identity {
		if err := ca.Write(dir, name); err != nil {
			t.Fatal(err)
		}
		id, err := mtls.Load(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "api "+r.URL.Path) })
	srv := httptest.NewUnstartedServer(debug.Mount(api))
	srv.TLS = identity("wallet").Server()
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelInfo)
	srv.StartTLS()
	t.Cleanup(srv.Close)

	clients := map[string]*http.Client{}
	for _, name := range []string{"ops", "gateway"} {
		transport := identity(name).Transport("wallet")
		t.Cleanup(transport.CloseIdleConnections)
		clients[name] = &http.Client{Transport: transport, Timeout: 10 * time.Second}
	}
	const pprof = "/internal/debug/pprof/"
	for _, tt := range []struct {
		who, path string
		code      int
		body      string
	}{
		{"ops", pprof, 200, "heap"},
		{"ops", pprof + "goroutine?debug=1", 200, "goroutine profile"},
		{"ops", pprof + "heap", 200, "\x1f\x8b"},
		{"ops", pprof + "profile?seconds=1", 200, "\x1f\x8b"},
		{"ops", pprof + "nothing", 404, "Unknown profile"},
		{"gateway", pprof, 403, "forbidden"},
		{"gateway", pprof + "heap", 403, "forbidden"},
		{"gateway", "/internal/debug/../debug/pprof/heap", 403, "forbidden"},
		{"gateway", "/v1/wallets", 200, "api /v1/wallets"},
		{"ops", "/internal/reviews", 200, "api /internal/reviews"},
	} {
		resp, err := clients[tt.who].Get(srv.URL + tt.path)
		if err != nil {
			t.Fatalf("%s %s: %v", tt.who, tt.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tt.code || !strings.Contains(string(body), tt.body) {
			t.Errorf("%s %s: got %d %.60q %v, want %d %q", tt.who, tt.path, resp.StatusCode, body, err, tt.code, tt.body)
		}
	}
}
