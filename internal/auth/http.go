package auth

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/mtls"
)

type Handler struct {
	svc      *Service
	verifier *authn.Verifier
}

func NewHandler(svc *Service, verifier *authn.Verifier) *Handler {
	return &Handler{svc: svc, verifier: verifier}
}

// Register adds the routes. Everything is for the gateway, except the lookup of a user by ID:
// it needs no token, so only the service that sends emails may call it.
func (h *Handler) Register(mux *http.ServeMux) {
	public := http.NewServeMux()
	h.registerPublic(public)
	mux.Handle("/v1/auth/", mtls.Allow("gateway")(clientip.FromGateway(httpx.Routes(public))))
	mux.Handle("GET /internal/users/{id}", mtls.Allow("notification")(httpx.HandlerFunc(h.user)))
}

func (h *Handler) registerPublic(mux *http.ServeMux) {
	mux.Handle("POST /v1/auth/register", httpx.HandlerFunc(h.registerUser))
	mux.Handle("POST /v1/auth/login", httpx.HandlerFunc(h.login))
	mux.Handle("POST /v1/auth/logout", httpx.HandlerFunc(h.logout))
	mux.Handle("POST /v1/auth/refresh", httpx.HandlerFunc(h.refresh))
	mux.Handle("GET /v1/auth/me", h.verifier.Require(httpx.HandlerFunc(h.me)))
	mux.HandleFunc("/", httpx.NotFound)
}

type (
	credentials struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	refreshRequest struct {
		RefreshToken string `json:"refresh_token"`
	}
	userResponse struct {
		ID        uuid.UUID `json:"id"`
		Email     string    `json:"email"`
		Roles     []string  `json:"roles"`
		CreatedAt time.Time `json:"created_at"`
	}
	tokenResponse struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
	}
)

func (h *Handler) registerUser(w http.ResponseWriter, r *http.Request) error {
	var req credentials
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	u, err := h.svc.Register(r.Context(), req.Email, req.Password)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusCreated, toUserResponse(u))
	return nil
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) error {
	var req credentials
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	t, err := h.svc.Login(r.Context(), req.Email, req.Password)
	if blocked, ok := errors.AsType[*BlockedError](err); ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(blocked.Wait.Seconds()))))
		return httpx.NewError(http.StatusTooManyRequests, "too_many_attempts", blocked.Error())
	}
	if err != nil {
		return err
	}
	writeTokens(w, r, t)
	return nil
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) error {
	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	t, err := h.svc.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		return err
	}
	writeTokens(w, r, t)
	return nil
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) error {
	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	if err := h.svc.Logout(r.Context(), req.RefreshToken); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) error {
	userID, ok := authn.UserID(r.Context())
	if !ok {
		return authn.ErrMissingToken
	}

	u, err := h.svc.User(r.Context(), userID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toUserResponse(u))
	return nil
}

func (h *Handler) user(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return ErrUserNotFound
	}
	u, err := h.svc.User(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toUserResponse(u))
	return nil
}

func toUserResponse(u User) userResponse {
	return userResponse{ID: u.ID, Email: u.Email, Roles: u.Roles, CreatedAt: u.CreatedAt}
}

func writeTokens(w http.ResponseWriter, r *http.Request, t Tokens) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, r, http.StatusOK, tokenResponse{
		AccessToken:  t.Access,
		TokenType:    "Bearer",
		ExpiresIn:    int(t.ExpiresIn.Seconds()),
		RefreshToken: t.Refresh,
	})
}
