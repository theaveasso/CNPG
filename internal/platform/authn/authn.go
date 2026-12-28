package authn

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

const (
	Issuer   = "cnpg-auth"
	Audience = "cnpg-api"

	clockSkew = 30 * time.Second
)

var (
	ErrMissingToken = fmt.Errorf("%w: missing bearer token", apperr.ErrUnauthenticated)
	ErrInvalidToken = fmt.Errorf("%w: invalid or expired access token", apperr.ErrUnauthenticated)
)

// RoleReviewer may decide about transfers that look risky.
const RoleReviewer = "reviewer"

// Claims is what a token says about its user.
type Claims struct {
	UserID uuid.UUID
	Roles  []string
}

type tokenClaims struct {
	jwt.RegisteredClaims
	Roles []string `json:"roles,omitempty"`
}

type Verifier struct {
	keys   func() keySet
	parser *jwt.Parser

	services []trustedService
}

type trustedService struct {
	verifier *Verifier
	methods  []string
}

func NewVerifier(public ed25519.PublicKey) *Verifier {
	keys := keySet{{public: public}}
	return newVerifier(func() keySet { return keys })
}

// LoadVerifier accepts every key in the file. It notices when the file changes.
func LoadVerifier(path string) (*Verifier, error) {
	keys, err := loadKeys(path, false)
	if err != nil {
		return nil, err
	}
	return newVerifier(keys), nil
}

func newVerifier(keys func() keySet) *Verifier {
	return &Verifier{
		keys: keys,
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
			jwt.WithIssuer(Issuer),
			jwt.WithAudience(Audience),
			jwt.WithExpirationRequired(),
			jwt.WithIssuedAt(),
			jwt.WithLeeway(clockSkew),
		),
	}
}

func KeyID(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return base64.RawURLEncoding.EncodeToString(sum[:8])
}

func (v *Verifier) Verify(token string) (Claims, error) {
	var claims tokenClaims
	if _, err := v.parser.ParseWithClaims(token, &claims, v.keyFor); err != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: bad subject: %w", ErrInvalidToken, err)
	}
	return Claims{UserID: userID, Roles: claims.Roles}, nil
}

func (v *Verifier) keyFor(t *jwt.Token) (any, error) {
	id, _ := t.Header["kid"].(string)
	return v.keys().find(id, time.Now())
}

func (v *Verifier) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			httpx.Error(w, r, ErrMissingToken)
			return
		}

		claims, err := v.Verify(token)
		if err != nil {
			slog.InfoContext(r.Context(), "access token rejected", "err", err)
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			httpx.Error(w, r, ErrInvalidToken)
			return
		}

		next.ServeHTTP(w, r.WithContext(withClaims(r.Context(), claims)))
	})
}

func bearerToken(header string) (string, bool) {
	scheme, token, _ := strings.Cut(header, " ")
	return token, strings.EqualFold(scheme, "Bearer") && token != ""
}

// RequireRole lets a user through only if their token has the role. It comes after Require.
func RequireRole(role string) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, _ := r.Context().Value(claimsKey{}).(Claims)
			if !slices.Contains(claims.Roles, role) {
				httpx.Error(w, r, fmt.Errorf("%w: only a %s can do this", apperr.ErrForbidden, role))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type claimsKey struct{}

func withClaims(ctx context.Context, c Claims) context.Context {
	ctx = context.WithValue(ctx, claimsKey{}, c)
	return logging.With(ctx, slog.String("user_id", c.UserID.String()))
}

func UserID(ctx context.Context) (uuid.UUID, bool) {
	c, ok := ctx.Value(claimsKey{}).(Claims)
	return c.UserID, ok
}
