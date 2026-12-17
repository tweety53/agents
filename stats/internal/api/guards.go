package api

import (
	"net/http"

	"github.com/tweety53/agents/stats/internal/guard"
)

// listGuards backs GET /api/v1/guards: what each guard does and the panels
// they are drawn in, so the dashboard holds no second copy.
func listGuards(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"groups": guard.Groups, "guards": guard.Info})
}
