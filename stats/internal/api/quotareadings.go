package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

// QuotaReadingStore is the store dependency the quota-reading endpoints
// need, defined at the consumer and wired through WithQuotaReadings.
type QuotaReadingStore interface {
	QuotaReadings(ctx context.Context, from, to string) ([]store.QuotaReading, error)
	PutQuotaReading(ctx context.Context, day string, pct float64) error
	DeleteQuotaReading(ctx context.Context, day string) error
}

var _ QuotaReadingStore = (*store.Store)(nil)

// maxQuotaWindowDays bounds one GET's inclusive window, in days.
const maxQuotaWindowDays = 366

// WithQuotaReadings registers the /api/v1/quota-readings routes against s.
func WithQuotaReadings(s QuotaReadingStore) Option {
	return func(o *serverOptions) { o.quotaReadings = s }
}

type quotaReadingHandler struct {
	store  QuotaReadingStore
	logger *slog.Logger
}

func parseDay(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("day %q is not YYYY-MM-DD", s)
	}
	return d, nil
}

// list serves GET /api/v1/quota-readings?from=YYYY-MM-DD&to=YYYY-MM-DD: the
// readings of the inclusive window, in day order, the window at most
// maxQuotaWindowDays long.
func (h *quotaReadingHandler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := parseDay(q.Get("from"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "from: "+err.Error())
		return
	}
	to, err := parseDay(q.Get("to"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "to: "+err.Error())
		return
	}
	if to.Before(from) || to.Sub(from) >= maxQuotaWindowDays*24*time.Hour {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("the window must run forwards and span at most %d days", maxQuotaWindowDays))
		return
	}
	out, err := h.store.QuotaReadings(r.Context(), q.Get("from"), q.Get("to"))
	if err != nil {
		status, msg := mapStoreError(h.logger, "list quota readings", err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// put serves PUT /api/v1/quota-readings/{day} with {"pct": 0..100}.
func (h *quotaReadingHandler) put(w http.ResponseWriter, r *http.Request) {
	day := r.PathValue("day")
	if _, err := parseDay(day); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var in struct {
		Pct *float64 `json:"pct"`
	}
	if err := decodeJSONBody(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.Pct == nil || *in.Pct < 0 || *in.Pct > 100 {
		writeError(w, http.StatusBadRequest, "pct must be a number from 0 to 100")
		return
	}
	if err := h.store.PutQuotaReading(r.Context(), day, *in.Pct); err != nil {
		status, msg := mapStoreError(h.logger, "put quota reading "+day, err)
		writeError(w, status, msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// clear serves DELETE /api/v1/quota-readings/{day}; an absent day is no error.
func (h *quotaReadingHandler) clear(w http.ResponseWriter, r *http.Request) {
	day := r.PathValue("day")
	if _, err := parseDay(day); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.store.DeleteQuotaReading(r.Context(), day); err != nil {
		status, msg := mapStoreError(h.logger, "delete quota reading "+day, err)
		writeError(w, status, msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
