package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

const startTimeout = time.Minute

var services = []string{"auth", "wallet", "transfer", "notification", "webhook", "gateway"}

type system struct {
	dir   string
	env   []string
	api   string
	addrs map[string]string
}

func startSystem(t *testing.T) *system {
	t.Helper()
	if testing.Short() {
		t.Skip("starts every service")
	}
	s := &system{dir: t.TempDir()}
	build := exec.Command("go", "build", "-o", s.dir+string(filepath.Separator), "./cmd/...")
	build.Dir = testkit.ModuleRoot()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	s.run(t, "keygen")
	s.run(t, "devca")

	addrs := map[string]string{}
	for _, name := range []string{"AUTH_HTTP", "AUTH_INTERNAL", "WALLET_HTTP", "WALLET_INTERNAL", "WALLET_GRPC",
		"TRANSFER_METRICS", "TRANSFER_INTERNAL", "TRANSFER_GRPC", "NOTIFICATION_HTTP", "NOTIFICATION_INTERNAL",
		"WEBHOOK_HTTP", "WEBHOOK_INTERNAL", "GATEWAY_HTTP", "GATEWAY_METRICS", "GATEWAY_INTERNAL"} {
		addrs[name] = freeAddr(t)
		s.set(name+"_ADDR", addrs[name])
	}
	port := func(name string) string { return "localhost" + addrs[name][strings.LastIndex(addrs[name], ":"):] }
	s.api, s.addrs = "http://"+addrs["GATEWAY_HTTP"], addrs

	for _, service := range services[:5] {
		upper := strings.ToUpper(service)
		s.set(upper+"_OWNER_DATABASE_URL", database(t, "cnpg", "cnpg", "e2e_"+service))
		s.set(upper+"_DATABASE_URL", database(t, service+"_app", uuid.NewString(), "e2e_"+service))
		s.set(upper+"_NATS_URL", infra.nats)
		s.set(upper+"_AUTH_PUBLIC_KEY_FILE", "secrets/auth_ed25519.pub.pem")
	}
	for name, value := range map[string]string{
		"AUTH_PRIVATE_KEY_FILE":           "secrets/auth_ed25519.pem",
		"WALLET_TRANSFER_PUBLIC_KEY_FILE": "secrets/transfer_ed25519.pub.pem",
		"WALLET_REDIS_URL":                infra.redis,
		"WALLET_BALANCES_EVERY":           "1s",
		"TRANSFER_PRIVATE_KEY_FILE":       "secrets/transfer_ed25519.pem",
		"TRANSFER_REDIS_URL":              infra.redis,
		"TRANSFER_WALLET_ADDR":            "dns:///" + port("WALLET_GRPC"),
		"NOTIFICATION_SMTP_ADDR":          infra.smtp,
		"NOTIFICATION_AUTH_ADDR":          port("AUTH_INTERNAL"),
		"WEBHOOK_ALLOW_PRIVATE_ADDRESSES": "true",
		"GATEWAY_AUTH_PUBLIC_KEY_FILE":    "secrets/auth_ed25519.pub.pem",
		"GATEWAY_REDIS_URL":               infra.redis,
		"GATEWAY_WALLET_ADDR":             "dns:///" + port("WALLET_GRPC"),
		"GATEWAY_TRANSFER_ADDR":           "dns:///" + port("TRANSFER_GRPC"),
		"GATEWAY_AUTH_ADDR":               port("AUTH_INTERNAL"),
		"GATEWAY_WEBHOOK_ADDR":            port("WEBHOOK_INTERNAL"),
		"GATEWAY_WALLET_HTTP_ADDR":        port("WALLET_INTERNAL"),
	} {
		s.set(name, value)
	}

	for _, service := range services {
		s.start(t, service)
	}
	probes := map[string]string{"auth": "AUTH_HTTP", "wallet": "WALLET_HTTP", "transfer": "TRANSFER_METRICS",
		"notification": "NOTIFICATION_HTTP", "webhook": "WEBHOOK_HTTP", "gateway": "GATEWAY_METRICS"}
	for _, service := range services {
		eventually(t, startTimeout, service+" is ready", func() error {
			resp, err := http.Get("http://" + addrs[probes[service]] + "/readyz")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("%d %s", resp.StatusCode, body)
			}
			return nil
		})
	}
	return s
}

func (s *system) set(name, value string) { s.env = append(s.env, name+"="+value) }

func (s *system) command(name string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	cmd := exec.Command(filepath.Join(s.dir, name), args...)
	cmd.Dir = s.dir
	cmd.Env = s.env
	for _, keep := range []string{"PATH", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "HOME"} {
		if v, ok := os.LookupEnv(keep); ok {
			cmd.Env = append(cmd.Env, keep+"="+v)
		}
	}
	return cmd
}

func (s *system) run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := s.command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

func (s *system) start(t *testing.T, service string) {
	t.Helper()
	cmd := s.command(service)
	var log logBuffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("%s said:\n%s", service, log.tail())
		}
	})
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := strings.Split(b.buf.String(), "\n")
	return strings.Join(lines[max(0, len(lines)-40):], "\n")
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func database(t *testing.T, user, password, name string) string {
	t.Helper()
	u, err := url.Parse(infra.postgres)
	if err != nil {
		t.Fatal(err)
	}
	u.User, u.Path = url.UserPassword(user, password), "/"+name
	return u.String()
}

func queryDB(t *testing.T, service, sql string) (int, error) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database(t, "cnpg", "cnpg", "e2e_"+service))
	if err != nil {
		return 0, err
	}
	defer conn.Close(t.Context())
	var n int
	return n, conn.QueryRow(t.Context(), sql).Scan(&n)
}

func eventually(t *testing.T, timeout time.Duration, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after %s: %v", what, timeout, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type client struct {
	t     *testing.T
	api   string
	token string
}

func (c client) send(method, path, key string, body any, status int) map[string]any {
	c.t.Helper()
	code, raw := c.raw(method, path, key, body)
	if code != status {
		c.t.Fatalf("%s %s: got %d %s, want %d", method, path, code, raw, status)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		c.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
	}
	return out
}

func (c client) raw(method, path, key string, body any) (int, []byte) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.api+path, r)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func (c client) wantBalance(wallet string, want int64) {
	c.t.Helper()
	got := c.send("GET", "/v1/wallets/"+wallet+"/balance", "", nil, 200)["balance"].(map[string]any)["amount"]
	if got != float64(want) {
		c.t.Errorf("balance of %s = %v, want %d", wallet, got, want)
	}
}
