package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"sync"

	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func newProxy(to Upstream) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(to.URL)
			pr.SetXForwarded()
			// One address, the client's: the services behind us shouldn't have to read a list.
			pr.Out.Header.Set(clientip.Header, clientip.From(pr.In.Context()).String())
			pr.Out.Header.Set(httpx.RequestIDHeader, httpx.RequestIDFrom(pr.In.Context()))
		},
		Transport: otelhttp.NewTransport(to.Transport),
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(httpx.RequestIDHeader)
			return nil
		},
		ErrorHandler: proxyError,
		BufferPool:   buffers,
	}
}

// bufferPool lends the proxies the 32 KB buffer they copy each answer with.
type bufferPool struct{ sync.Pool }

var buffers = &bufferPool{sync.Pool{New: func() any { return new([32 << 10]byte) }}}

func (p *bufferPool) Get() []byte  { return p.Pool.Get().(*[32 << 10]byte)[:] }
func (p *bufferPool) Put(b []byte) { p.Pool.Put((*[32 << 10]byte)(b)) }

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
