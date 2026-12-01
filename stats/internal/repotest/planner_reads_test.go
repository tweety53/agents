package repotest

// TestPlannerKeepsOneRunningDraft pins planning's one running design file: a
// planner round reads and rewrites <sdd>/planner/draft.md, which carries the
// code facts, the settled answers and the open questions, so no round reads
// a file another round left beside it.

import (
	"strings"
	"testing"
)

func TestPlannerKeepsOneRunningDraft(t *testing.T) {
	t.Parallel()
	design := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "2. Design")), " ")
	for _, want := range []string{"`<sdd>/planner/draft.md`", "the design's one running file", "## Facts", "### Settled", "## Questions", "## Answers"} {
		if !strings.Contains(design, want) {
			t.Errorf("plan.md's Design lacks %q", want)
		}
	}
	for _, gone := range []string{"round-<r>.md", "findings.md", "every file under"} {
		if strings.Contains(design, gone) {
			t.Errorf("plan.md's Design still names %q", gone)
		}
	}
}
