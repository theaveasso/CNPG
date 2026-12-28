package webhook

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/webhook/webhookdb"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register adds the routes to mux. They all need the caller that authn.Require adds.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("POST /v1/webhooks/endpoints", httpx.HandlerFunc(h.createEndpoint))
	mux.Handle("GET /v1/webhooks/endpoints", httpx.HandlerFunc(h.listEndpoints))
	mux.Handle("GET /v1/webhooks/endpoints/{id}", onID(ErrEndpointNotFound, h.getEndpoint))
	mux.Handle("PATCH /v1/webhooks/endpoints/{id}", onID(ErrEndpointNotFound, h.updateEndpoint))
	mux.Handle("DELETE /v1/webhooks/endpoints/{id}", onID(ErrEndpointNotFound, h.deleteEndpoint))
	mux.Handle("POST /v1/webhooks/endpoints/{id}/rotate-secret", onID(ErrEndpointNotFound, h.rotateSecret))
	mux.Handle("POST /v1/webhooks/endpoints/{id}/enable", onID(ErrEndpointNotFound, h.enableEndpoint))
	mux.Handle("POST /v1/webhooks/endpoints/{id}/ping", onID(ErrEndpointNotFound, h.ping))
	mux.Handle("GET /v1/webhooks/endpoints/{id}/deliveries", onID(ErrEndpointNotFound, h.listDeliveries))
	mux.Handle("GET /v1/webhooks/deliveries/{id}", onID(ErrDeliveryNotFound, h.getDelivery))
	mux.Handle("POST /v1/webhooks/deliveries/{id}/replay", onID(ErrDeliveryNotFound, h.replay))
}

func (h *Handler) createEndpoint(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		URL        string   `json:"url"`
		EventTypes []string `json:"event_types"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	e, secret, err := h.svc.CreateEndpoint(r.Context(), caller(r), req.URL, req.EventTypes)
	if err != nil {
		return err
	}
	writeSecret(w, r, http.StatusCreated, e, secret)
	return nil
}

func (h *Handler) listEndpoints(w http.ResponseWriter, r *http.Request) error {
	endpoints, err := h.svc.Endpoints(r.Context(), caller(r))
	if err != nil {
		return err
	}
	out := make([]endpointResponse, len(endpoints))
	for i, e := range endpoints {
		out[i] = toEndpoint(e)
	}
	httpx.WriteJSON(w, r, http.StatusOK, map[string]any{"endpoints": out})
	return nil
}

func (h *Handler) getEndpoint(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	e, err := h.svc.Endpoint(r.Context(), caller(r), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toEndpoint(e))
	return nil
}

func (h *Handler) updateEndpoint(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	var req struct {
		URL        *string  `json:"url"`
		EventTypes []string `json:"event_types"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	e, err := h.svc.UpdateEndpoint(r.Context(), caller(r), id, req.URL, req.EventTypes)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toEndpoint(e))
	return nil
}

func (h *Handler) deleteEndpoint(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	if err := h.svc.DeleteEndpoint(r.Context(), caller(r), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) rotateSecret(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	var req struct {
		OverlapSeconds *int32 `json:"overlap_seconds"`
	}
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req); err != nil {
			return err
		}
	}
	var overlap *time.Duration
	if req.OverlapSeconds != nil {
		d := time.Duration(*req.OverlapSeconds) * time.Second
		overlap = &d
	}
	e, secret, err := h.svc.RotateSecret(r.Context(), caller(r), id, overlap)
	if err != nil {
		return err
	}
	writeSecret(w, r, http.StatusOK, e, secret)
	return nil
}

func (h *Handler) enableEndpoint(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	e, err := h.svc.EnableEndpoint(r.Context(), caller(r), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toEndpoint(e))
	return nil
}

func (h *Handler) ping(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	delivery, err := h.svc.Ping(r.Context(), caller(r), id)
	if err != nil {
		return err
	}
	writeQueued(w, r, delivery)
	return nil
}

func (h *Handler) listDeliveries(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	limit, err := httpx.QueryInt(r, "limit", DefaultPageSize)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	page, err := h.svc.Deliveries(r.Context(), caller(r), id, query.Get("state"), query.Get("cursor"), limit)
	if err != nil {
		return err
	}
	out := deliveriesResponse{Deliveries: make([]deliveryResponse, len(page.Deliveries)), NextCursor: page.NextCursor}
	for i, d := range page.Deliveries {
		out.Deliveries[i] = toDelivery(d.ListDeliveriesRow, d.LastAttempt)
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h *Handler) getDelivery(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	d, err := h.svc.Delivery(r.Context(), caller(r), id)
	if err != nil {
		return err
	}
	out := deliveryDetailResponse{Payload: d.Payload, History: make([]attemptResponse, len(d.History))}
	for i, a := range d.History {
		out.History[i] = toAttempt(a)
	}
	var last *webhookdb.WebhookAttempt
	if len(d.History) > 0 {
		last = &d.History[0]
	}
	out.deliveryResponse = toDelivery(webhookdb.ListDeliveriesRow{
		ID: d.ID, EndpointID: d.EndpointID, EventID: d.EventID, EventType: d.EventType, State: d.State,
		Attempts: d.Attempts, NextAttemptAt: d.NextAttemptAt, CreatedAt: d.CreatedAt,
	}, last)
	httpx.WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h *Handler) replay(w http.ResponseWriter, r *http.Request, id uuid.UUID) error {
	if err := h.svc.Replay(r.Context(), caller(r), id); err != nil {
		return err
	}
	writeQueued(w, r, id)
	return nil
}

func caller(r *http.Request) uuid.UUID {
	id, _ := authn.UserID(r.Context())
	return id
}

func onID(notFound error, fn func(http.ResponseWriter, *http.Request, uuid.UUID) error) http.Handler {
	return httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			return notFound
		}
		return fn(w, r, id)
	})
}

type endpointResponse struct {
	ID                  uuid.UUID  `json:"id"`
	URL                 string     `json:"url"`
	EventTypes          []string   `json:"event_types"`
	Status              string     `json:"status"`
	ConsecutiveFailures int32      `json:"consecutive_failures"`
	FailingSince        *time.Time `json:"failing_since,omitempty"`
	DisabledAt          *time.Time `json:"disabled_at,omitempty"`
	DisabledReason      string     `json:"disabled_reason,omitempty"`
	OldSecretExpiresAt  *time.Time `json:"old_secret_expires_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

func toEndpoint(e Endpoint) endpointResponse {
	status := "enabled"
	if e.DisabledAt != nil {
		status = "disabled"
	}
	return endpointResponse{
		ID:                  e.ID,
		URL:                 e.Url,
		EventTypes:          e.EventTypes,
		Status:              status,
		ConsecutiveFailures: e.ConsecutiveFailures,
		FailingSince:        e.FailingSince,
		DisabledAt:          e.DisabledAt,
		DisabledReason:      e.DisabledReason,
		OldSecretExpiresAt:  e.OldSecretExpiresAt,
		CreatedAt:           e.CreatedAt,
	}
}

// writeSecret is the only answer with a secret in it. No cache may keep it.
func writeSecret(w http.ResponseWriter, r *http.Request, status int, e Endpoint, secret string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, r, status, struct {
		endpointResponse
		Secret string `json:"secret"`
	}{toEndpoint(e), secret})
}

func writeQueued(w http.ResponseWriter, r *http.Request, delivery uuid.UUID) {
	httpx.WriteJSON(w, r, http.StatusAccepted, map[string]string{"id": delivery.String(), "state": StatePending})
}

type attemptResponse struct {
	Status      *int32    `json:"status"` // null when nothing answered
	Error       string    `json:"error,omitempty"`
	DurationMs  int32     `json:"duration_ms"`
	AttemptedAt time.Time `json:"attempted_at"`
}

func toAttempt(a webhookdb.WebhookAttempt) attemptResponse {
	return attemptResponse{Status: a.Status, Error: a.Error, DurationMs: a.DurationMs, AttemptedAt: a.AttemptedAt}
}

type deliveryResponse struct {
	ID            uuid.UUID        `json:"id"`
	EndpointID    uuid.UUID        `json:"endpoint_id"`
	EventID       uuid.UUID        `json:"event_id"`
	EventType     string           `json:"event_type"`
	State         string           `json:"state"`
	Attempts      int32            `json:"attempts"`
	NextAttemptAt *time.Time       `json:"next_attempt_at,omitempty"`
	LastAttempt   *attemptResponse `json:"last_attempt,omitempty"`
	CreatedAt     time.Time        `json:"created_at"`
}

func toDelivery(d webhookdb.ListDeliveriesRow, last *webhookdb.WebhookAttempt) deliveryResponse {
	out := deliveryResponse{
		ID: d.ID, EndpointID: d.EndpointID, EventID: d.EventID, EventType: d.EventType,
		State: d.State, Attempts: d.Attempts, CreatedAt: d.CreatedAt,
	}
	if d.State == StatePending {
		out.NextAttemptAt = &d.NextAttemptAt
	}
	if last != nil {
		a := toAttempt(*last)
		out.LastAttempt = &a
	}
	return out
}

type deliveriesResponse struct {
	Deliveries []deliveryResponse `json:"deliveries"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

type deliveryDetailResponse struct {
	deliveryResponse
	Payload json.RawMessage   `json:"payload"`
	History []attemptResponse `json:"history"`
}
