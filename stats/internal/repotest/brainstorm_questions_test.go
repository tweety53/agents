package repotest

// TestBrainstormAsksOnlyClassifiedQuestions pins KAN-1110's question
// classifier: planning asks only the questions the operator would care about, and
// every other ambiguity takes its recommended option under `## Auto-taken`.

import (
	"strings"
	"testing"
)

func TestBrainstormAsksOnlyClassifiedQuestions(t *testing.T) {
	t.Parallel()
	design := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "2. Design")), " ")
	for _, want := range []string{
		"is asked when the operator would care",
		"the options are different approaches",
		"none can honestly be recommended",
		"a wrong pick is costly to undo once landed",
		"the pick adds or drops something the ticket or a mockup states",
		"the options differ by a task or more",
		"## Auto-taken",
		"Now-or-later is never asked",
		"silence answers nothing",
		"no auto-taken decision",
	} {
		if !strings.Contains(design, want) {
			t.Errorf("plan.md's Design lacks %q", want)
		}
	}
	if strings.Contains(design, "however small") {
		t.Error("plan.md's Design still asks every ambiguity")
	}
	if strings.Contains(design, "[architectural]") || strings.Contains(design, "[impactful") {
		t.Error("plan.md's Design still labels questions architectural or impactful")
	}
}
