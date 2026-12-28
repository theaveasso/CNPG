package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/theaveasso/cnpg/internal/webhook/signature"
)

type delivery struct {
	header http.Header
	body   []byte
}

type receiver struct {
	url string
	mu  sync.Mutex
	got []delivery
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got = append(r.got, delivery{req.Header, body})
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

func (r *receiver) types(secret string) (map[string]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	types := map[string]int{}
	for _, d := range r.got {
		if err := signature.Verify(d.header, d.body, time.Now(), secret); err != nil {
			return nil, fmt.Errorf("%w: %s", err, d.body)
		}
		var evt struct{ Type string }
		if err := json.Unmarshal(d.body, &evt); err != nil {
			return nil, err
		}
		types[evt.Type]++
	}
	return types, nil
}

func signUp(t *testing.T, api, name string) client {
	t.Helper()
	c := client{t: t, api: api}
	login := map[string]any{"email": name + "@example.com", "password": "correct horse battery"}
	c.send("POST", "/v1/auth/register", "", login, 201)
	c.token = c.send("POST", "/v1/auth/login", "", login, 200)["access_token"].(string)
	return c
}

func TestEverything(t *testing.T) {
	s := startSystem(t)
	s.checkCallers(t)
	alice, bob := signUp(t, s.api, "alice"), signUp(t, s.api, "bob")
	newWallet := func(c client, currency string) string {
		return c.send("POST", "/v1/wallets", "", map[string]any{"currency": currency}, 201)["id"].(string)
	}
	dollars, riel, bobs := newWallet(alice, "USD"), newWallet(alice, "KHR"), newWallet(bob, "USD")

	hook := newReceiver(t)
	secret := bob.send("POST", "/v1/webhooks/endpoints", "",
		map[string]any{"url": hook.url, "event_types": []string{"wallet.transfer.received.v1", "transfer.refunded.v1"}}, 201)["secret"].(string)

	usd := func(n int) map[string]any { return map[string]any{"amount": n, "currency": "USD"} }
	for range 2 {
		alice.send("POST", "/v1/wallets/"+dollars+"/deposits", "deposit-1", usd(10_000), 201)
	}
	alice.wantBalance(dollars, 10_000)

	pay := map[string]any{"from": dollars, "to": bobs, "amount": 3_000, "currency": "USD"}
	transfer := alice.send("POST", "/v1/transfers", "transfer-1", pay, 201)
	if transfer["status"] != "completed" {
		t.Fatalf("transfer = %v, want completed", transfer)
	}
	if again := alice.send("POST", "/v1/transfers", "transfer-1", pay, 201); again["id"] != transfer["id"] {
		t.Errorf("the retry is another transfer: %v and %v", again["id"], transfer["id"])
	}
	alice.wantBalance(dollars, 7_000)
	bob.wantBalance(bobs, 3_000)
	if code, body := bob.raw("GET", "/v1/wallets/"+dollars+"/balance", "", nil); code != 404 {
		t.Errorf("Bob reads Alice's balance: got %d %s, want 404", code, body)
	}

	refund := bob.send("POST", "/v1/transfers/"+transfer["id"].(string)+"/refunds", "refund-1", map[string]any{"amount": 500}, 201)
	if refund["status"] != "completed" {
		t.Fatalf("refund = %v, want completed", refund)
	}
	alice.wantBalance(dollars, 7_500)
	bob.wantBalance(bobs, 2_500)

	quote := alice.send("POST", "/v1/fx/quotes", "", map[string]any{"from": dollars, "to": riel, "sell_amount": 2_000}, 201)
	amount := func(field string) int64 { return int64(quote[field].(map[string]any)["amount"].(float64)) }
	alice.send("POST", "/v1/fx/conversions", "convert-1", map[string]any{"quote_id": quote["id"]}, 201)
	alice.wantBalance(dollars, 7_500-amount("total"))
	alice.wantBalance(riel, amount("buy"))

	today := time.Now().UTC().Format(time.DateOnly)
	code, statement := alice.raw("GET", "/v1/wallets/"+dollars+"/statement.csv?from="+today+"&to="+time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly), "", nil)
	if closing := fmt.Sprintf("closing balance,,%.2f,USD", float64(7_500-amount("total"))/100); code != 200 || !strings.Contains(string(statement), closing) {
		t.Errorf("statement: %d\n%swant %q", code, statement, closing)
	}

	eventually(t, 30*time.Second, "Bob's webhooks", func() error {
		types, err := hook.types(secret)
		if err == nil && types["wallet.transfer.received.v1"] != 1 || types["transfer.refunded.v1"] != 1 {
			err = fmt.Errorf("got %v", types)
		}
		return err
	})
	eventually(t, 30*time.Second, "the emails", func() error {
		return errors.Join(gotMail("alice", "You sent 30.00 USD", "You got 5.00 USD back"), gotMail("bob", "You received 30.00 USD"))
	})
	eventually(t, 30*time.Second, "a stored balance", func() error {
		if n, err := queryDB(t, "wallet", `SELECT count(*) FROM balance_snapshots`); err != nil || n == 0 {
			return fmt.Errorf("%d snapshots, %w", n, err)
		}
		return nil
	})
	eventually(t, 30*time.Second, "the transfer service's own job", func() error {
		if n, err := queryDB(t, "transfer", `SELECT count(*) FROM job_runs WHERE job = 'retention' AND status = 'succeeded'`); err != nil || n == 0 {
			return fmt.Errorf("%d runs, %w", n, err)
		}
		return nil
	})
	if out := s.run(t, "books", "-wait", "30s"); !strings.Contains(out, "2 transfers match the money they moved") {
		t.Errorf("the books: %s", out)
	}
}

func gotMail(name string, subjects ...string) error {
	resp, err := http.Get(infra.mail + "/api/v1/search?query=to:" + name + "@example.com")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var found struct{ Messages []struct{ Subject string } }
	if err := json.NewDecoder(resp.Body).Decode(&found); err != nil {
		return err
	}
	got := map[string]int{}
	for _, m := range found.Messages {
		got[m.Subject]++
	}
	for _, subject := range subjects {
		if got[subject] != 1 {
			return fmt.Errorf("%s got %v, want one %q", name, got, subject)
		}
	}
	return nil
}
