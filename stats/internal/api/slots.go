package api

import (
	"maps"
	"net/http"
	"slices"
)

// listSlots backs GET /api/v1/slots: the review-panel slots of panelSlots, in
// name order, so the dashboard draws them without a second copy of the list.
func listSlots(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]string{"slots": slices.Sorted(maps.Keys(panelSlots))})
}
