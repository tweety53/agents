package store

import (
	"os"
	"strings"
	"testing"
)

// TestExtraDispatchDescriptionsMatchReviewCatalog keeps
// extraDispatchDescriptions in step with the Reviews column of the slot
// table in skills/flow/fragments/review-catalog.md, the text the map copies.
func TestExtraDispatchDescriptionsMatchReviewCatalog(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../../skills/flow/fragments/review-catalog.md")
	if err != nil {
		t.Fatalf("read review-catalog.md: %v", err)
	}
	for slot, desc := range extraDispatchDescriptions {
		_, rest, _ := strings.Cut(desc, " — ")
		row := "| `" + slot + "` | " + rest + " |"
		if !strings.Contains(string(doc), row) {
			t.Errorf("review-catalog.md carries no row starting %q", row)
		}
	}
}
