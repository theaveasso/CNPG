// Package health serves a service's probes. Liveness, on /healthz, says the process
// answers. Readiness, on /readyz, says it can do its job, so it should get traffic.
package health

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

const (
	checkTimeout = 2 * time.Second
	// Shorter, so a slow optional dependency can't make the whole probe time out.
	optionalTimeout = 500 * time.Millisecond
)

type Check struct {
	name     string
	ping     func(context.Context) error
	optional bool
}

// Require makes readiness fail while the dependency is down.
func Require(name string, ping func(context.Context) error) Check {
	return Check{name: name, ping: ping}
}

// Optional reports the dependency, and stays ready without it.
func Optional(name string, ping func(context.Context) error) Check {
	return Check{name: name, ping: ping, optional: true}
}

// run returns in time even if ping ignores its context, like a NATS client that is reconnecting.
func (c Check) run(ctx context.Context) error {
	timeout := checkTimeout
	if c.optional {
		timeout = optionalTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.ping(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type Probes struct {
	logger   *slog.Logger
	checks   []Check
	down     []atomic.Bool
	draining atomic.Bool
}

func New(logger *slog.Logger, checks ...Check) *Probes {
	return &Probes{logger: logger, checks: checks, down: make([]atomic.Bool, len(checks))}
}

func (p *Probes) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", p.live)
	mux.HandleFunc("GET /readyz", p.ready)
}

// live checks no dependency: restarting every copy doesn't fix a database.
func (p *Probes) live(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

type readiness struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

// ready names what is down. Why it is down goes to the log only, because
// the error has addresses and user names in it.
func (p *Probes) ready(w http.ResponseWriter, r *http.Request) {
	if p.draining.Load() {
		httpx.WriteJSON(w, r, http.StatusServiceUnavailable, readiness{Status: "draining"})
		return
	}

	errs := make([]error, len(p.checks))
	var wg sync.WaitGroup
	for i, c := range p.checks {
		wg.Go(func() { errs[i] = c.run(r.Context()) })
	}
	wg.Wait()

	status, body := http.StatusOK, readiness{Status: "ready", Checks: map[string]string{}}
	for i, c := range p.checks {
		p.logChange(r.Context(), i, errs[i])
		body.Checks[c.name] = "up"
		if errs[i] != nil {
			body.Checks[c.name] = "down"
			if !c.optional {
				status, body.Status = http.StatusServiceUnavailable, "unavailable"
			}
		}
	}
	httpx.WriteJSON(w, r, status, body)
}

func (p *Probes) logChange(ctx context.Context, i int, err error) {
	if p.down[i].Swap(err != nil) == (err != nil) {
		return
	}
	if err != nil {
		p.logger.WarnContext(ctx, "dependency down", "dependency", p.checks[i].name, "optional", p.checks[i].optional, "err", err)
		return
	}
	p.logger.InfoContext(ctx, "dependency up again", "dependency", p.checks[i].name)
}

// Drain returns a context for the servers. When ctx ends, readiness fails at once, and
// the servers stop only after delay: time for load balancers to send new requests elsewhere.
func (p *Probes) Drain(ctx context.Context, delay time.Duration) context.Context {
	serving, stop := context.WithCancel(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() {
		defer stop()
		p.draining.Store(true)
		p.logger.Info("shutting down", "drain_delay", delay)
		time.Sleep(delay)
	})
	return serving
}

// Probe asks the service listening on addr if it is ready. The images have no shell
// and no curl, so the binary checks itself.
func Probe(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	client := &http.Client{Timeout: checkTimeout + time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/readyz")
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Errorf("healthcheck: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}
