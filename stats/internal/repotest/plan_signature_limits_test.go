package repotest

// TestPlanSignaturesHoldProjectLintLimits pins KAN-1169: the planner writes no
// signature the project's lint would reject.

import (
	"strings"
	"testing"
)

func TestPlanSignaturesHoldProjectLintLimits(t *testing.T) {
	t.Parallel()
	d := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "3. Artifacts and plan")), " ")
	if want := "within the limits the project's lint configuration declares"; !strings.Contains(d, want) {
		t.Errorf("plan.md's Artifacts and plan lacks %q", want)
	}
}
