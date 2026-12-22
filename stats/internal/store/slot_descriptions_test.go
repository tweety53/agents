package store

import (
	"os"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestSlotDescriptionsMatchReviewCatalog keeps every current slot's
// slotDescriptions line in step with the Reviews column of the slot table in
// skills/flow/fragments/review-catalog.md, the text the map copies, and a
// description on every retired one.
func TestSlotDescriptionsMatchReviewCatalog(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../../skills/flow/fragments/review-catalog.md")
	if err != nil {
		t.Fatalf("read review-catalog.md: %v", err)
	}
	for _, slot := range records.CurrentPanelSlots {
		_, rest, _ := strings.Cut(slotDescriptions[slot], " — ")
		row := "| `" + slot + "` | " + rest + " |"
		if rest == "" || !strings.Contains(string(doc), row) {
			t.Errorf("review-catalog.md carries no row starting %q", row)
		}
	}
	// The catalog no longer lists a retired slot, but its rows still show one.
	for _, slot := range records.RetiredPanelSlots {
		label, rest, _ := strings.Cut(slotDescriptions[slot], " — ")
		if strings.ToLower(label) != slot || rest == "" {
			t.Errorf("retired slot %s is described as %q, want its own label and a text", slot, slotDescriptions[slot])
		}
	}
}
