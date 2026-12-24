package records

import "testing"

func TestLabel(t *testing.T) {
	t.Parallel()
	round := func(n int) *int { return &n }
	for _, tc := range []struct {
		d    Dispatch
		want string
	}{
		{Dispatch{Kind: "task", Role: "implementer", TaskID: "3", Attempt: 1}, "Implementing task 3"},
		{Dispatch{Kind: "task", Role: "implementer", TaskID: "3", Attempt: 2}, "Implementing task 3, attempt 2"},
		{Dispatch{Kind: "task", Role: "implementer", TaskID: "1+2"}, "Implementing tasks 1, 2"},
		{Dispatch{Kind: "task", Role: "implementer", Part: "13+14"}, "Implementing tasks 13, 14"},
		{Dispatch{Kind: "task", Role: "implementer", TaskID: "3", Round: round(2)}, "Fixing review findings on task 3, round 2"},
		{Dispatch{Kind: "task", Role: "reviewer", TaskID: "3"}, "Reviewing task 3"},
		{Dispatch{Kind: "task", Role: "panel-reviewer", Part: "3+4", Round: round(1)}, "Reviewing tasks 3, 4 after fix 1"},
		{Dispatch{Kind: "task", Role: "implementer", Key: "docs-sweep"}, "docs-sweep"},
		{Dispatch{Kind: "recommit", Role: "fixer", TaskID: "7", Round: round(1)}, "Re-committing task 7, attempt 1"},
		{Dispatch{Kind: "recommit", Role: "implementer", Part: "1+2", Round: round(2)}, "Re-committing tasks 1, 2, attempt 2"},
		{Dispatch{Kind: "test-fix", Role: "fixer", Round: round(2)}, "Fixing test failures, round 2"},
		{Dispatch{Kind: "test-fix", Role: "implementer", Round: round(1), Part: "full-suite"}, "Fixing the full test suite, round 1"},
		{Dispatch{Kind: "fix", Role: "fixer", Round: round(2)}, "Fixing defect, round 2"},
		{Dispatch{Kind: "fix", Role: "fixer", Round: round(18), Part: "admin"}, "Fixing defect, round 18 · admin"},
		{Dispatch{Kind: "fix", Role: "fixer", Key: "late-fix"}, "Fixing defect"},
		{Dispatch{Kind: "minor-fix", Role: "fixer", Round: round(0)}, "Fixing minor review findings, round 0"},
		{Dispatch{Kind: "panel-fix", Role: "fixer", Round: round(1)}, "Fixing code review findings, round 1"},
		{Dispatch{Kind: "panel-fix", Role: "fixer", Round: round(2), Part: "1"}, "Fixing code review findings, round 2 · 1"},
		{Dispatch{Kind: "panel-fix", Role: "fixer", Round: round(2), Part: "2", Attempt: 3}, "Fixing code review findings, round 2 · 2, attempt 3"},
		{Dispatch{Kind: "panel", Role: "panel-reviewer", Round: round(0), Slot: "test-proof"}, "Code review round 0: test proof"},
		{Dispatch{Kind: "panel", Role: "panel-reviewer", Round: round(1), Slot: "primary+test-sanity", Part: "gymie"}, "Code review round 1: primary, test sanity · gymie"},
		{Dispatch{Kind: "panel", Role: "panel-reviewer"}, "Code review"},
		{Dispatch{Kind: "fix-review", Role: "panel-reviewer", Round: round(2)}, "Reviewing fix round 2"},
		{Dispatch{Kind: "visual-verify", Role: "visual-verifier", Round: round(2)}, "Checking the UI, round 2"},
		{Dispatch{Kind: "visual-verify", Role: "visual-verifier", Round: round(2), Part: "1of3"}, "Checking the UI, round 2 · 1of3"},
		{Dispatch{Kind: "visual-verify", Role: "visual-verifier", Round: round(2), Part: "2of3"}, "Checking the UI, round 2 · 2of3"},
		{Dispatch{Kind: "explore", Role: "explorer", Round: round(1)}, "Exploring the code"},
		{Dispatch{Kind: "designer", Role: "designer", Round: round(1)}, "Designing, round 1"},
		{Dispatch{Kind: "triage", Role: "general", Round: round(1)}, "Triaging a failing check, round 1"},
		{Dispatch{Kind: "qa", Role: "qa-tester", Round: round(1)}, "Running QA checklist, round 1"},
		{Dispatch{Kind: "graph-check", Role: "graph-checker", Round: round(1)}, "Checking the test graph"},
		{Dispatch{Kind: "operator", Role: "operator-asked", Round: round(2), Key: "operator-2"}, "operator-2"},
		{Dispatch{Kind: "self-review", Role: "self-review-pass", Key: "self-review-kan-1-pass"}, "Self-review: review pass"},
		{Dispatch{Kind: "self-review", Role: "fixer", Key: "self-review-kan-1-fix-2"}, "self-review-kan-1-fix-2"},
		{Dispatch{Kind: "other", Role: "general", Key: "verify-gymie"}, "verify-gymie"},
		{Dispatch{Kind: "other", Role: "general"}, "general"},
	} {
		if got := Label(tc.d); got != tc.want {
			t.Errorf("Label(%s, %s, %q) = %q, want %q", tc.d.Kind, tc.d.Role, tc.d.Key, got, tc.want)
		}
	}
}
