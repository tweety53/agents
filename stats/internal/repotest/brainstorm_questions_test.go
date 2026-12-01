package repotest

// TestBrainstormAsksOnlyClassifiedQuestions pins what planning asks: a question
// only when no option can honestly be recommended or a wrong pick is costly to undo,
// every other ambiguity taking its recommended option under `## Auto-taken`.

import (
	"strings"
	"testing"
)

func TestBrainstormAsksOnlyClassifiedQuestions(t *testing.T) {
	t.Parallel()
	design := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "2. Design")), " ")
	for _, want := range []string{
		"no option can honestly be recommended",
		"a wrong pick is costly to undo once landed",
		"otherwise take the recommended option and list it under `## Auto-taken`",
		"Silence answers nothing",
		"only the operator's answer closes a question",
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
