// Package debug lets our ops tools profile a running service: where its time and memory go,
// and what every goroutine waits for.
package debug

import (
	"net/http"
	"net/http/pprof"

	"github.com/theaveasso/cnpg/internal/platform/mtls"
)

// Mount serves api, and the profiler next to it under /internal/debug/pprof/. Only the ops
// certificate gets that far, so api must be on a port with mutual TLS. Importing pprof also adds
// it to http.DefaultServeMux, which no server of ours may use.
func Mount(api http.Handler) http.Handler {
	profiler := http.NewServeMux()
	profiler.HandleFunc("GET /internal/debug/pprof/profile", pprof.Profile)
	profiler.HandleFunc("GET /internal/debug/pprof/trace", pprof.Trace)
	// Index finds the other profiles by the path it was made for.
	profiler.Handle("GET /internal/debug/pprof/", http.StripPrefix("/internal", http.HandlerFunc(pprof.Index)))

	mux := http.NewServeMux()
	mux.Handle("/internal/debug/", mtls.Allow("ops")(profiler))
	mux.Handle("/", api)
	return mux
}
