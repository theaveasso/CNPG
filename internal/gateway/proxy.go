package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func newProxy(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out.Header.Set(httpx.RequestIDHeader, httpx.RequestIDFrom(pr.In.Context()))
		},
		Transport: otelhttp.NewTransport(&http.Transport{
			DialContext:           (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   100,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
		}),
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(httpx.RequestIDHeader)
			return nil
		},
		ErrorHandler: proxyError,
	}
}

func proxyError(w http.ResponseWriter, r *http.Request, err error) {
	var sizeErr *http.MaxBytesError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		httpx.Error(w, r, errUpstreamTimeout)
	case errors.Is(err, context.Canceled):
		// The client hung up: no one to answer.
	case errors.As(err, &sizeErr):
		httpx.Error(w, r, errBodyTooLarge)
	default:
		httpx.Error(w, r, fmt.Errorf("%w: %v", errUpstreamDown, err))
	}
}
