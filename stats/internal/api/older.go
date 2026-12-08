package api

// older.go — the older-defect routes: a late review's `older:` lines,
// recorded per change and listed across a project's changes. Filing them
// into Jira is jira.go's fileOlder.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/tweety53/agents/stats/internal/records"
)

// ApplyOlderRecord records one older defect against rw, refusing an empty
// text before the store is touched.
func ApplyOlderRecord(ctx context.Context, rw RecordWriter, projectKey, change string, in records.Older) (records.Older, error) {
	if in.Text == "" {
		return records.Older{}, fmt.Errorf("%w: text is required: an older defect with no line records nothing", ErrInvalidRecord)
	}
	return rw.RecordOlder(ctx, projectKey, change, records.Older{Text: in.Text})
}

// recordOlder serves POST /api/v1/records/{project}/{change}/older: 201
// with the stored row, an identical text's existing row included.
func (h *recordHandler) recordOlder(w http.ResponseWriter, r *http.Request) {
	project, change := r.PathValue("project"), r.PathValue("change")
	var in records.Older
	if err := decodeJSONBody(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out, err := ApplyOlderRecord(r.Context(), h.store, project, change, in)
	if err != nil {
		if errors.Is(err, ErrInvalidRecord) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, msg := mapStoreError(h.logger, fmt.Sprintf("record older for %s/%s", project, change), err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// listOlder serves GET /api/v1/older/{project}: the project's older
// defects across its changes, in id order.
func (h *recordHandler) listOlder(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	out, err := h.store.ListOlder(r.Context(), project, false)
	if err != nil {
		status, msg := mapStoreError(h.logger, "list older for "+project, err)
		writeError(w, status, msg)
		return
	}
	if out == nil {
		out = []records.Older{}
	}
	writeJSON(w, http.StatusOK, out)
}
