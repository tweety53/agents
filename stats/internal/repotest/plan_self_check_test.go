package repotest

// TestPlannerChecksItsPlanAgainstTheRubric pins that the planner applies the
// plan checker's two code-facing lenses to its own plan before returning it.

import (
	"strings"
	"testing"
)

func TestPlannerChecksItsPlanAgainstTheRubric(t *testing.T) {
	t.Parallel()
	d := strings.Join(strings.Fields(section(t, "skills/flow/brainstorm-planner.md", "D. Basic Workflow #3")), " ")
	for _, want := range []string{"skills/flow/plan-review-rubric.md", "**Implementation readiness**", "**Codebase details**", "fix every"} {
		if !strings.Contains(d, want) {
			t.Errorf("brainstorm-planner.md section D lacks %q", want)
		}
	}
}
