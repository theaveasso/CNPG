package fx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	refreshAfter = 30 * time.Second
	retryAfter   = 5 * time.Second
	fetchTimeout = 2 * time.Second
	maxBody      = 1 << 20
)

// HTTP reads rates from a URL that answers
//
//	{"base": "USD", "as_of": "2026-01-02T15:04:05Z", "rates": {"KHR": "4012.5"}}
//
// It asks again every 30 seconds at most. If the source is down, it keeps the last
// answer, which stays usable until it is older than Rates.MaxAge.
type HTTP struct {
	url    string
	name   string
	client *http.Client
	now    func() time.Time

	mu   sync.Mutex
	last ratesResponse
	next time.Time
	err  error
}

type ratesResponse struct {
	Base  string                 `json:"base"`
	AsOf  time.Time              `json:"as_of"`
	Rates map[string]json.Number `json:"rates"`
}

func NewHTTP(u *url.URL) *HTTP {
	return &HTTP{
		url:  u.String(),
		name: u.Host,
		now:  time.Now,
		client: &http.Client{
			Timeout:       fetchTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (h *HTTP) Name() string { return h.name }

func (h *HTTP) Rate(ctx context.Context, a, b string) (Rate, error) {
	table, err := h.table(ctx)
	if err != nil {
		return Rate{}, err
	}
	other := b
	if table.Base == b {
		other = a
	}
	n, ok := table.Rates[other]
	if !ok || (table.Base != a && table.Base != b) {
		return Rate{}, fmt.Errorf("no price for %s/%s", a, b)
	}
	price, err := ParsePrice(n.String())
	if err != nil {
		return Rate{}, err
	}
	return Rate{Base: table.Base, Quote: other, Mid: price, AsOf: table.AsOf, Source: h.name}, nil
}

// The lock is held during the fetch, so many quotes at once make one request.
func (h *HTTP) table(ctx context.Context) (ratesResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.now().Before(h.next) {
		var fresh ratesResponse
		fresh, h.err = h.fetch(context.WithoutCancel(ctx))
		if h.err == nil {
			h.last = fresh
			h.next = h.now().Add(refreshAfter)
		} else {
			h.next = h.now().Add(retryAfter)
		}
	}
	if h.last.Rates == nil {
		return ratesResponse{}, h.err
	}
	return h.last, nil
}

func (h *HTTP) fetch(ctx context.Context) (ratesResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
	if err != nil {
		return ratesResponse{}, errors.New("bad rates URL")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		// The URL can hold an API key, so it stays out of the error.
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return ratesResponse{}, fmt.Errorf("fetch rates: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ratesResponse{}, fmt.Errorf("fetch rates: status %d", resp.StatusCode)
	}
	var r ratesResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&r); err != nil {
		return ratesResponse{}, fmt.Errorf("decode rates: %w", err)
	}
	if r.Base == "" || r.AsOf.IsZero() || len(r.Rates) == 0 {
		return ratesResponse{}, errors.New("rates need base, as_of and rates")
	}
	return r, nil
}
