package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// confidenceStore is what the confidence-estimate routes (KAN-1130) read and
// write. New registers the routes when its RecordStore also satisfies this,
// which *store.Store does.
type confidenceStore interface {
	ConfidenceTags(ctx context.Context) ([]records.ConfidenceTag, error)
	ConfidenceSummary(ctx context.Context) (store.ConfidenceSummary, error)
	ReviewConfidenceEstimate(ctx context.Context, projectKey string, id int64, status, reason string) error
}

var _ confidenceStore = (*store.Store)(nil)

type confidenceHandler struct {
	store  confidenceStore
	logger *slog.Logger
}

// tags serves GET /api/v1/confidence-tags: every tag in use, alphabetically.
func (h *confidenceHandler) tags(w http.ResponseWriter, r *http.Request) {
	out, err := h.store.ConfidenceTags(r.Context())
	if err != nil {
		status, msg := mapStoreError(h.logger, "confidence tags", err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// review serves PATCH /api/v1/confidence/{project}/estimates/{id}/review:
// the operator's approve or decline of an estimate, or its move back to
// to-review, with an optional reason. 204 on success, 404 for an id the
// project has no estimate for, 400 for a status outside the three.
func (h *confidenceHandler) review(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "estimate id must be a number")
		return
	}
	var in struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if err := decodeJSONBody(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.store.ReviewConfidenceEstimate(r.Context(), project, id, in.Status, in.Reason); err != nil {
		status, msg := mapStoreError(h.logger, fmt.Sprintf("review confidence estimate %d", id), err)
		writeError(w, status, msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type confidenceWeekDTO struct {
	Week    string `json:"week"`
	Plans   int    `json:"plans"`
	Average *int   `json:"average"`
}

type confidenceSummaryDTO struct {
	Scored       int                          `json:"scored"`
	Average      *int                         `json:"average"`
	ToReview     int                          `json:"toReview"`
	Low          int                          `json:"low"`
	DecidedTotal int                          `json:"decidedTotal"`
	Weeks        []confidenceWeekDTO          `json:"weeks"`
	Queue        []records.ConfidenceEstimate `json:"queue"`
	Decided      []records.ConfidenceEstimate `json:"decided"`
}

// summary serves GET /api/v1/stats/confidence-summary: the Confidence page,
// planning estimates only -- the tiles (plans scored, their average, how
// many wait for a decision, how many are low), the score by week, the
// decision queue lowest score first and the decided plans newest first.
// The average, overall or of a week, is null when no plan was scored.
func (h *confidenceHandler) summary(w http.ResponseWriter, r *http.Request) {
	s, err := h.store.ConfidenceSummary(r.Context())
	if err != nil {
		status, msg := mapStoreError(h.logger, "confidence summary", err)
		writeError(w, status, msg)
		return
	}
	weeks := make([]confidenceWeekDTO, 0, len(s.Weeks))
	for _, wk := range s.Weeks {
		weeks = append(weeks, confidenceWeekDTO{Week: wk.Week.Format(time.DateOnly), Plans: wk.Plans, Average: wk.Average})
	}
	writeJSON(w, http.StatusOK, confidenceSummaryDTO{
		Scored: s.Scored, Average: s.Average, ToReview: s.ToReview, Low: s.Low, DecidedTotal: s.Decided,
		Weeks: weeks, Queue: s.Queue, Decided: s.DecidedRows,
	})
}
