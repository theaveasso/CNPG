package gateway

import (
	"crypto/ed25519"
	"encoding/csv"
	"fmt"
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
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/wallet"
)

func serveFiles(t *testing.T, walletAPI http.Handler) (get func(user uuid.UUID, path string) (*http.Response, string, error)) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test")
	}
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := authn.NewSigner(key, time.Minute)
	verifier := authn.NewVerifier(signer.PublicKey())
	quiet := slog.New(slog.DiscardHandler)
	serve := func(h http.Handler, limit time.Duration) *url.URL {
		srv := httptest.NewUnstartedServer(h)
		srv.Config.ReadTimeout, srv.Config.WriteTimeout = limit, limit
		srv.Config.ErrorLog = slog.NewLogLogger(quiet.Handler(), slog.LevelError)
		srv.Start()
		t.Cleanup(srv.Close)
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	upstream := serve(httpx.Chain(verifier.Require(walletAPI), httpx.Observe(), httpx.AccessLog(quiet), httpx.Recover(quiet)), 0)
	gateway := serve(New(Config{
		Auth:       Upstream{upstream, http.DefaultTransport},
		WalletHTTP: Upstream{upstream, http.DefaultTransport},
		Verifier:   verifier,
		Redis:      newTestRedis(t, redisURL),
		IPLimit:    100,
		UserLimit:  100,
		Logger:     quiet,
	}), 500*time.Millisecond)

	return func(user uuid.UUID, path string) (*http.Response, string, error) {
		t.Helper()
		token, err := signer.Sign(user, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.NewRequestWithContext(t.Context(), "GET", gateway.JoinPath("/").String()+strings.TrimPrefix(path, "/"), nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp, string(body), err
	}
}

func TestStatementThroughServices(t *testing.T) {
	t.Parallel()
	pool := testPool(t, walletURL)
	wallets := wallet.NewService(wallet.NewStore(pool))
	mux := http.NewServeMux()
	wallet.NewHandler(wallets, nil).Register(mux)
	get := serveFiles(t, mux)

	alice, bob := uuid.New(), uuid.New()
	acc, err := wallets.CreateWallet(t.Context(), alice.String(), "USD")
	if err != nil {
		t.Fatal(err)
	}
	for _, amount := range []int64{1234, 5} {
		if _, err := wallets.Deposit(t.Context(), acc.ID.String(), wallet.Money{Amount: amount, Currency: "USD"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	from, to := now.AddDate(0, 0, -1).Format(time.DateOnly), now.AddDate(0, 0, 1).Format(time.DateOnly)
	path := "/v1/wallets/" + acc.ID.String() + "/statement.csv?from=" + from + "&to="

	resp, body, err := get(alice, path+to)
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/csv; charset=utf-8" ||
		resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="statement-`+from+`-to-`+to+`.csv"` {
		t.Fatalf("got %d %v %v %s", resp.StatusCode, resp.Header, err, body)
	}
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range records {
		got = append(got, strings.Join(r[1:5], " "))
	}
	want := []string{"description amount balance currency", "opening balance  0.00 USD", "deposit 12.34 12.34 USD", "deposit 0.05 12.39 USD", "closing balance  12.39 USD"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("statement = %q, want %q", got, want)
	}

	for _, tt := range []struct {
		name string
		user uuid.UUID
		path string
		code int
		want string
	}{
		{"someone else's wallet", bob, path + to, 404, "not_found"},
		{"no such day", alice, path + "2026-02-30", 422, "invalid_input"},
		{"not a wallet", alice, "/v1/wallets/x/statement.csv?from=2026-01-01&to=2026-01-01", 422, "invalid_input"},
	} {
		if resp, body, err := get(tt.user, tt.path); err != nil || resp.StatusCode != tt.code || !strings.Contains(body, tt.want) {
			t.Errorf("%s: got %d %s %v, want %d %s", tt.name, resp.StatusCode, body, err, tt.code, tt.want)
		}
	}
}

func TestSlowDownload(t *testing.T) {
	t.Parallel()
	const lines = 15
	cut := uuid.New()
	get := serveFiles(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _ := authn.UserID(r.Context())
		for i := range lines {
			if user == cut && i == lines/2 {
				panic(http.ErrAbortHandler)
			}
			fmt.Fprintf(w, "line %d\n", i)
			http.NewResponseController(w).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	const path = "/v1/wallets/x/statement.csv"
	if _, body, err := get(uuid.New(), path); err != nil || strings.Count(body, "\n") != lines {
		t.Errorf("a download three times as long as the server's limits: %d of %d lines, %v", strings.Count(body, "\n"), lines, err)
	}
	if _, body, err := get(cut, path); err == nil {
		t.Errorf("the wallet stopped halfway, and the client read %q without an error", body)
	}
}
