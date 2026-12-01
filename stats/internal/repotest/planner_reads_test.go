package repotest

// TestPlannerReadsLatestRoundOnly pins KAN-1110's rolling round state: a
// planner round reads the latest round file with its answers and findings.md, and
// the latest round file alone carries the design's whole state.

import (
	"strings"
	"testing"
)

func TestPlannerReadsLatestRoundOnly(t *testing.T) {
	t.Parallel()
	design := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "2. Design")), " ")
	for _, want := range []string{"findings.md", "never an earlier round file", "**Findings outlive the round:**", "### Settled"} {
		if !strings.Contains(design, want) {
			t.Errorf("plan.md's Design lacks %q", want)
		}
	}
	if strings.Contains(design, "every file under") {
		t.Error("plan.md's Design still reads every file under the planner directory")
	}
}
