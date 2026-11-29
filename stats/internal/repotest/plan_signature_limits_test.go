package repotest

// TestPlanSignaturesHoldProjectLintLimits pins KAN-1169: the planner writes no
// signature the project's lint would reject.

import (
	"strings"
	"testing"
)

func TestPlanSignaturesHoldProjectLintLimits(t *testing.T) {
	t.Parallel()
	d := strings.Join(strings.Fields(section(t, "skills/flow/brainstorm-planner.md", "D. Basic Workflow #3")), " ")
	if want := "within the limits the project's lint configuration declares"; !strings.Contains(d, want) {
		t.Errorf("brainstorm-planner.md section D lacks %q", want)
	}
}
