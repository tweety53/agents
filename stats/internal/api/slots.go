package api

import (
	"net/http"
	"slices"

	"github.com/tweety53/agents/stats/internal/records"
)

// listSlots backs GET /api/v1/slots: records.PanelSlots in name
// order, retired ones included, so the dashboard draws every run's slots
// without a second copy of the list.
func listSlots(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]string{"slots": slices.Sorted(slices.Values(records.PanelSlots()))})
}
