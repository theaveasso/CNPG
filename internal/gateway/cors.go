package gateway

import (
	"net/http"
	"slices"

	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

func cors(origins []string) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := w.Header()
			header.Add("Vary", "Origin")
			origin := r.Header.Get("Origin")
			allowed := origin != "" && slices.Contains(origins, origin)
			if allowed {
				header.Set("Access-Control-Allow-Origin", origin)
				header.Set("Access-Control-Expose-Headers", "X-Request-ID, Retry-After, "+"X-RateLimit-Limit, X-RateLimit-Remaining, Idempotent-Replayed")
			}
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				if allowed {
					header.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE")
					header.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Request-ID")
					header.Set("Access-Control-Max-Age", "600") // the browser can skip preflights for ten minutes
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
