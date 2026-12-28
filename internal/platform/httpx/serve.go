package httpx

import (
	"context"
	"net/http"
	"time"
)

// Serve speaks TLS if srv has a TLSConfig.
func Serve(ctx context.Context, srv *http.Server, timeout time.Duration) error {
	failed := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			failed <- srv.ListenAndServeTLS("", "")
			return
		}
		failed <- srv.ListenAndServe()
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
