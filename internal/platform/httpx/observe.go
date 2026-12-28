package httpx

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var requestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_request_duration_seconds",
	Help:    "How long HTTP requests took, by method, route and status code.",
	Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
}, []string{"method", "route", "code"})

type routeKey struct{}

// Observe traces and measures each request. It must be the outermost middleware.
func Observe(opts ...otelhttp.Option) Middleware {
	opts = append(opts, otelhttp.WithFilter(func(r *http.Request) bool { return !quiet(r) }))
	traced := otelhttp.NewMiddleware("http", opts...)
	return func(next http.Handler) http.Handler {
		return traced(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if quiet(r) {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			route := new(string)
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), routeKey{}, route)))

			if *route == "" {
				*route = "unmatched"
			}
			if rec.status == 0 {
				rec.status = http.StatusOK
			}
			method := methodLabel(r.Method)
			span := trace.SpanFromContext(r.Context())
			span.SetName(method + " " + *route)
			span.SetAttributes(attribute.String("http.route", *route))
			requestDuration.WithLabelValues(method, *route, strconv.Itoa(rec.status)).Observe(time.Since(start).Seconds())
		}))
	}
}

// Routes tells Observe which pattern matched, like /v1/wallets/{id}.
// With one mux inside another, the inner pattern wins.
func Routes(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		route, ok := r.Context().Value(routeKey{}).(*string)
		if i := strings.Index(r.Pattern, "/"); ok && *route == "" && i >= 0 {
			*route = r.Pattern[i:]
		}
	})
}

// methodLabel keeps clients from creating a new series with every made-up method.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	}
	return "OTHER"
}

func quiet(r *http.Request) bool {
	switch r.URL.Path {
	case "/healthz", "/readyz", "/metrics":
		return true
	}
	return false
}
