// Package mtls is mutual TLS between our services. Each one proves who it is with a
// certificate from our CA that has its name in it, and checks who is calling the same way.
// Being inside our network proves nothing.
package mtls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/theaveasso/cnpg/internal/platform/reload"
	"google.golang.org/grpc/credentials"
)

// Like our gRPC servers do, so that a client shows the certificate it has now.
const maxConnectionAge = 10 * time.Minute

// An Identity is a service's certificate and private key, and the CA that every certificate
// it accepts must come from. When the files change, new connections use the new ones.
type Identity struct {
	files *reload.Files[material]
}

type material struct {
	cert    tls.Certificate
	cas     *x509.CertPool
	expires time.Time
}

// Load reads ca.pem, cert.pem and key.pem in dir. ca.pem can have several CAs, so a new one
// can be trusted before any certificate from it is in use.
func Load(dir string) (*Identity, error) {
	files, err := reload.New(parse,
		filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		return nil, fmt.Errorf("certificates in %s: %w (make certs makes new ones)", dir, err)
	}
	return &Identity{files: files}, nil
}

func parse(contents [][]byte) (material, error) {
	cas := x509.NewCertPool()
	if !cas.AppendCertsFromPEM(contents[0]) {
		return material{}, errors.New("no certificate in ca.pem")
	}
	cert, err := tls.X509KeyPair(contents[1], contents[2])
	if err != nil {
		return material{}, err
	}
	// Nobody would accept it otherwise, and here the reason is clear.
	chains, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: cas, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	if err != nil {
		return material{}, err
	}
	expires := cert.Leaf.NotAfter
	for _, c := range chains[0] {
		if c.NotAfter.Before(expires) {
			expires = c.NotAfter
		}
	}
	return material{cert: cert, cas: cas, expires: expires}, nil
}

// Expires is when the certificate, or the CA it came from, stops working.
func (id *Identity) Expires() time.Time {
	return id.files.Get().expires
}

func (id *Identity) RegisterMetrics() {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "tls_certificate_expiry_timestamp_seconds",
		Help: "When the certificate this service uses with our other services expires.",
	}, func() float64 { return float64(id.Expires().Unix()) })
}

// Server is the TLS config of an internal API. Every client must show a certificate from our
// CA. A handler still has to check whose it is, with Allow.
func (id *Identity) Server() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return id.server(), nil },
	}
}

func (id *Identity) server() *tls.Config {
	m := id.files.Get()
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{m.cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    m.cas,
		// A resumed session would skip the certificate that has changed since.
		SessionTicketsDisabled: true,
	}
}

// client is for one connection to the service called server, wherever it runs: its
// certificate must have that name in it.
func (id *Identity) client(server string) *tls.Config {
	m := id.files.Get()
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{m.cert},
		RootCAs:      m.cas,
		ServerName:   server,
	}
}

// HTTPServer serves an internal API.
func (id *Identity) HTTPServer(addr string, h http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           closeAfter(maxConnectionAge, h),
		ConnContext:       opened,
		TLSConfig:         id.Server(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       2 * time.Minute, // longer than our clients keep one
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

type openedKey struct{}

func opened(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, openedKey{}, time.Now())
}

// closeAfter answers the request, and then closes a connection that is older than age.
func closeAfter(age time.Duration, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if at, ok := r.Context().Value(openedKey{}).(time.Time); ok && time.Since(at) > age {
			w.Header().Set("Connection", "close")
		}
		h.ServeHTTP(w, r)
	})
}

// Transport makes HTTPS requests to the service called server, whatever host is in the URL.
func (id *Identity) Transport(server string) *http.Transport {
	dialer := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := tls.Dialer{NetDialer: dialer, Config: id.client(server)}
			return d.DialContext(ctx, network, addr)
		},
		// Never in plain text, even if the URL says http.
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, fmt.Errorf("mtls: the URL of %s must start with https", server)
		},
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}
}

// GRPCClient secures calls to the service called server.
func (id *Identity) GRPCClient(server string) credentials.TransportCredentials {
	return grpcCredentials{id: id, server: server}
}

// grpcCredentials are the usual TLS ones, made again for every connection.
type grpcCredentials struct {
	id     *Identity
	server string
}

func (c grpcCredentials) ClientHandshake(ctx context.Context, _ string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return credentials.NewTLS(c.id.client(c.server)).ClientHandshake(ctx, c.server, conn)
}

func (c grpcCredentials) ServerHandshake(conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return credentials.NewTLS(c.id.server()).ServerHandshake(conn)
}

func (c grpcCredentials) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "tls"}
}

func (c grpcCredentials) Clone() credentials.TransportCredentials { return c }

func (c grpcCredentials) OverrideServerName(string) error {
	return errors.New("mtls: the server name is fixed")
}
