package repotest

// TestPlannerDispatchesNothing pins that the planner reads the code itself: every
// planner dispatch carries the no-dispatch line, and no planning file keeps the
// retired PLANNING DELEGATION paragraph that let it launch Explore and Plan agents.

import (
	"strings"
	"testing"
)

func TestPlannerDispatchesNothing(t *testing.T) {
	t.Parallel()
	text := repoText(t, "skills/flow/plan.md")
	if want := "Dispatch no agent: read the code yourself with Read, Grep, Glob and Bash."; !strings.Contains(text, want) {
		t.Errorf("skills/flow/plan.md's planner prompt lacks %q", want)
	}
	for _, rel := range []string{"skills/flow/plan.md", "skills/flow-contracts/core.md", "skills/flow/SKILL.md"} {
		if strings.Contains(repoText(t, rel), "PLANNING DELEGATION") {
			t.Errorf("%s still carries the PLANNING DELEGATION paragraph", rel)
		}
	}
}
