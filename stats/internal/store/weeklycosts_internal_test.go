package store

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/stages"
)

// TestWeeklyCostStagesAreDeclared fails when a WeeklyCosts category names a
// stage key that is not in the stages Table.
func TestWeeklyCostStagesAreDeclared(t *testing.T) {
	t.Parallel()
	c := weeklyCostStages
	for _, k := range []string{c.selfReview, c.implementation, c.review, c.verify, c.planning} {
		if _, ok := stages.Name(k); !ok {
			t.Errorf("weekly-cost stage key %q is not in the stages Table", k)
		}
	}
}
