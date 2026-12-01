package repotest

// TestPlanCheckTriageScope pins the plan check's triage: one fresh final planner
// triages the report — it fixes what has one obvious fix, returns QUESTIONS for a
// design change, and records every finding still standing as an accepted risk.

import (
	"strings"
	"testing"
)

func TestPlanCheckTriageScope(t *testing.T) {
	t.Parallel()
	check := strings.Join(strings.Fields(section(t, "skills/flow/plan.md", "4. Plan check")), " ")
	for _, want := range []string{
		"flow-guard plan-check <worktree> <changeRoot>",
		"`skills/flow/plan-check-prompt.md` is canonical for the checks and the decision",
		"one fresh final planner",
		"returns `QUESTIONS`",
		"`Accepted: <finding> — <why>`",
		"nothing is checked a second time",
		"re-runs the check once",
		"not triaged again",
	} {
		if !strings.Contains(check, want) {
			t.Errorf("plan.md's Plan check lacks %q", want)
		}
	}
	if strings.Contains(check, "flow confidence") {
		t.Error("plan.md's Plan check still files a confidence estimate")
	}
}
