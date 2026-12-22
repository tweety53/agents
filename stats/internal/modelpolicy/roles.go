// Package modelpolicy is the role catalogue: each dispatch role's id, group
// and Does line. A role's allowed pairs are not here: they live in flowd's
// store, read with `flow policy get`.
package modelpolicy

// Entry is one role: its id, its group and its Does line.
type Entry struct {
	Role, Group, Does string
}

// Roles is every dispatch role in the order the Agent roles view draws them.
var Roles = []Entry{
	{"explorer", "Planning", "Reads the codebase to answer a planner's question."},
	{"designer", "Planning", "Draws undrawn UI elements in the project's design repo worktree."},
	{"planner", "Planning", "Plans the change in the main session (not a subagent); checked against its allowed pairs at kickoff."},
	{"decider", "Planning", "Reviews the plan summary and tasks (`plan-check`) or interactive request diff (`review-decide`) and picks task dependencies and paths, panel, and visual verify."},
	{"implementer", "Implementation", "Writes the code for one task, tests first."},
	{"fixer", "Implementation", "Fixes review findings, failing tests, missing commits, and verify defects."},
	{"operator-asked", "Implementation", "Executes one `/flow-interactive` request."},
	{"panel-reviewer", "Review", "Reviews the branch on pass 1."},
	{"panel-rerun", "Review", "Re-reviews the branch after a fix round."},
	{"visual-verifier", "Verification", "Checks captured screenshots against mockups."},
	{"qa-tester", "Verification", "Exercises the change's QA checklist in a real browser against the running app."},
	{"graph-checker", "Verification", "Checks and fixes the test-selection graph links of changed backend files against the running app."},
	{"self-review-pass", "Self-review", "Reviews a finished change and the run that built it."},
	{"general", "General", "Triages `undecided` test failures and tasks no other role fits."},
	{"pair-judge", "Pair choice", "Picks each dispatch's model and effort from its role's allowed pairs."},
}

// Does is role's Does line, "" for a role not in Roles.
func Does(role string) string {
	for _, e := range Roles {
		if e.Role == role {
			return e.Does
		}
	}
	return ""
}
