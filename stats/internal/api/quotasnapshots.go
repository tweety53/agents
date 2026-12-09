package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

// QuotaSnapshotStore is the store dependency the quota-snapshot endpoints
// need, defined at the consumer and wired through WithQuotaSnapshots.
type QuotaSnapshotStore interface {
	QuotaSnapshots(ctx context.Context, from, to time.Time) ([]store.QuotaSnapshot, error)
	LatestQuotaSnapshot(ctx context.Context) (store.QuotaSnapshot, bool, error)
	PutQuotaSnapshot(ctx context.Context, at time.Time, pct float64) error
}

var _ QuotaSnapshotStore = (*store.Store)(nil)

// maxQuotaWindow bounds one GET's window.
const maxQuotaWindow = 366 * 24 * time.Hour

// WithQuotaSnapshots registers the /api/v1/quota-snapshots routes against s.
func WithQuotaSnapshots(s QuotaSnapshotStore) Option {
	return func(o *serverOptions) { o.quotaSnapshots = s }
}

type quotaSnapshotHandler struct {
	store  QuotaSnapshotStore
	logger *slog.Logger
}

// list serves GET /api/v1/quota-snapshots?from=RFC3339&to=RFC3339: the
// snapshots taken in [from, to), in time order, the window at most 366 days.
func (h *quotaSnapshotHandler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := time.Parse(time.RFC3339, q.Get("from"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "from must be an RFC 3339 instant")
		return
	}
	to, err := time.Parse(time.RFC3339, q.Get("to"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "to must be an RFC 3339 instant")
		return
	}
	if !from.Before(to) || to.Sub(from) > maxQuotaWindow {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("the window must run forwards and span at most %s", maxQuotaWindow))
		return
	}
	out, err := h.store.QuotaSnapshots(r.Context(), from, to)
	if err != nil {
		status, msg := mapStoreError(h.logger, "list quota snapshots", err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// latest serves GET /api/v1/quota-snapshots/latest: the newest snapshot, or
// 204 when there is none.
func (h *quotaSnapshotHandler) latest(w http.ResponseWriter, r *http.Request) {
	s, ok, err := h.store.LatestQuotaSnapshot(r.Context())
	if err != nil {
		status, msg := mapStoreError(h.logger, "latest quota snapshot", err)
		writeError(w, status, msg)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

// put serves PUT /api/v1/quota-snapshots with {"pct": 0..100}, stamped with
// the server's now; the store skips it when a snapshot exists from the past hour.
func (h *quotaSnapshotHandler) put(w http.ResponseWriter, r *http.Request) {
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
	if err := h.store.PutQuotaSnapshot(r.Context(), time.Now(), *in.Pct); err != nil {
		status, msg := mapStoreError(h.logger, "put quota snapshot", err)
		writeError(w, status, msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
