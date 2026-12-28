package transfer

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/apperr"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
)

type (
	reviewResponse struct {
		ID              uuid.UUID          `json:"id"`
		SenderID        uuid.UUID          `json:"sender_id"`
		ReceiverID      *uuid.UUID         `json:"receiver_id"`
		From            uuid.UUID          `json:"from"`
		To              uuid.UUID          `json:"to"`
		Amount          int64              `json:"amount"`
		Currency        string             `json:"currency"`
		Status          Status             `json:"status"`
		FailureCode     string             `json:"failure_code,omitempty"`
		RefundOf        *uuid.UUID         `json:"refund_of,omitempty"`
		CreatedAt       time.Time          `json:"created_at"`
		ReviewExpiresAt *time.Time         `json:"review_expires_at,omitempty"`
		Decisions       []decisionResponse `json:"decisions"`
	}
	decisionResponse struct {
		Decision  string          `json:"decision"`
		Findings  json.RawMessage `json:"findings"`
		Signals   json.RawMessage `json:"signals"`
		DecidedBy *uuid.UUID      `json:"decided_by,omitempty"`
		Note      string          `json:"note,omitempty"`
		CreatedAt time.Time       `json:"created_at"`
	}
	reviewsResponse struct {
		Reviews []reviewResponse `json:"reviews"`
	}
)

type reviewHandler struct {
	svc       *Service
	reviewers []uuid.UUID
}

// NewReviewHandler serves the review API. It belongs on a port the gateway never forwards to, and
// still asks every caller for the access token of a user in reviewers.
func NewReviewHandler(svc *Service, verifier *authn.Verifier, reviewers []uuid.UUID, logger *slog.Logger) http.Handler {
	h := &reviewHandler{svc: svc, reviewers: reviewers}
	mux := http.NewServeMux()
	reviewer := func(fn httpx.HandlerFunc) http.Handler {
		return verifier.Require(h.onlyReviewers(fn))
	}
	mux.Handle("GET /internal/reviews", reviewer(h.list))
	mux.Handle("GET /internal/transfers/{id}", reviewer(h.get))
	mux.Handle("POST /internal/transfers/{id}/approve", reviewer(h.decide(true)))
	mux.Handle("POST /internal/transfers/{id}/reject", reviewer(h.decide(false)))
	mux.HandleFunc("/", httpx.NotFound)
	return httpx.Chain(httpx.Routes(mux), httpx.Observe(), httpx.RequestID, httpx.AccessLog(logger), httpx.Recover(logger))
}

func (h *reviewHandler) onlyReviewers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := authn.UserID(r.Context())
		if !ok || !slices.Contains(h.reviewers, user) {
			httpx.Error(w, r, fmt.Errorf("%w: only a reviewer can do this", apperr.ErrForbidden))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *reviewHandler) list(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.QueryInt(r, "limit", DefaultPageSize)
	if err != nil {
		return err
	}
	reviews, err := h.svc.Reviews(r.Context(), limit)
	if err != nil {
		return err
	}
	out := reviewsResponse{Reviews: make([]reviewResponse, len(reviews))}
	for i, v := range reviews {
		out.Reviews[i] = toReview(v)
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h *reviewHandler) get(w http.ResponseWriter, r *http.Request) error {
	review, err := h.svc.Review(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, r, http.StatusOK, toReview(review))
	return nil
}

func (h *reviewHandler) decide(approve bool) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Note string `json:"note"`
		}
		if err := httpx.DecodeJSON(w, r, &req); err != nil {
			return err
		}
		reviewer, _ := authn.UserID(r.Context())
		review, err := h.svc.Decide(r.Context(), r.PathValue("id"), Verdict{Approve: approve, Reviewer: reviewer, Note: req.Note})
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, r, http.StatusOK, toReview(review))
		return nil
	}
}

func toReview(r Review) reviewResponse {
	out := reviewResponse{
		ID:          r.ID,
		SenderID:    r.OwnerID,
		ReceiverID:  r.ReceiverID,
		From:        r.FromWalletID,
		To:          r.ToWalletID,
		Amount:      r.Amount,
		Currency:    r.Currency,
		Status:      r.Status,
		FailureCode: r.FailureCode,
		RefundOf:    r.RefundOf,
		CreatedAt:   r.CreatedAt.UTC(),
		Decisions:   make([]decisionResponse, len(r.Decisions)),
	}
	if r.Status == StatusInReview {
		expires := r.ReviewExpiresAt.Time.UTC()
		out.ReviewExpiresAt = &expires
	}
	for i, d := range r.Decisions {
		out.Decisions[i] = decisionResponse{
			Decision: d.Decision, Findings: d.Findings, Signals: d.Signals, DecidedBy: d.DecidedBy, Note: d.Note, CreatedAt: d.CreatedAt.UTC(),
		}
	}
	return out
}
