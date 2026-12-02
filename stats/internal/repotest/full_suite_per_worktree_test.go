package repotest

import (
	"strings"
	"testing"
)

// TestFullSuiteRunsPerWorktree pins the parent's pre-panel test-list run to
// every worktree of the resolved set (kan-1084 self-review, F1: the frontend's
// `## test` list first ran at flow.verify, after three panel rounds had
// reviewed that tree).
func TestFullSuiteRunsPerWorktree(t *testing.T) {
	t.Parallel()
	s := strings.Join(strings.Fields(section(t, "skills/flow/implement.md", "4. Execute (SDD + TDD)")), " ")
	for _, want := range []string{
		"**The parent runs the lint and test lists — never an implementer — before the panel.**",
		"run-verify-list <worktree> lint",
		"for each worktree in this run's resolved set",
		"flow-guard run-verify-list <worktree> test",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("skills/flow/implement.md section 4 lacks %q", want)
		}
	}
	for _, gone := range []string{"once on the canonical worktree", "run-verify-list <canonical-worktree> test"} {
		if strings.Contains(s, gone) {
			t.Errorf("skills/flow/implement.md section 4 still has %q", gone)
		}
	}
}

// TestVisualVerifyStopsItsStackAndVerifyChecksFreshness pins that
// visual-verify.md stops the stack it started and verify.md
// runs the dev-stack freshness check.
func TestVisualVerifyStopsItsStackAndVerifyChecksFreshness(t *testing.T) {
	t.Parallel()
	if want := "**Stop the stack this stage started.**"; !strings.Contains(repoText(t, "skills/flow/visual-verify.md"), want) {
		t.Errorf("skills/flow/visual-verify.md lacks %q", want)
	}
	if want := "flow-guard check-dev-stack-fresh"; !strings.Contains(repoText(t, "skills/flow/verify.md"), want) {
		t.Errorf("skills/flow/verify.md lacks %q", want)
	}
}

// TestImplementRendersCitedFrames pins that the cited design frames, never
// committed, are rendered into each worktree before the first dispatch reads
// them (kan-1165 self-review, S3).
func TestImplementRendersCitedFrames(t *testing.T) {
	t.Parallel()
	s := strings.Join(strings.Fields(section(t, "skills/flow/implement.md", "2. Isolate the workspace")), " ")
	for _, want := range []string{
		"**Cited design frames are rendered here, before the first dispatch**",
		"flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md",
		"passing `design.md` only when the change carries one",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("skills/flow/implement.md section 2 lacks %q", want)
		}
	}
}

// TestVerifyKeepsEachListsExitCode pins verify.md's list run: each list is
// waited on by its own pid and its exit printed, so exit 3 (no list declared,
// no output) and a failure are never lost to a bare `wait`.
func TestVerifyKeepsEachListsExitCode(t *testing.T) {
	t.Parallel()
	s := repoText(t, "skills/flow/verify.md")
	for _, want := range []string{
		"& l=$!", "& t=$!", `wait $l; echo "lint: exit $?"; wait $t; echo "test: exit $?"`,
		`>"$d/verify-lint.out" 2>&1`, `>"$d/verify-test.out" 2>&1`,
		"<key> - <model>", "A printed `<list>: exit 3`", "Any other printed non-zero exit",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("skills/flow/verify.md lacks %q", want)
		}
	}
	if strings.Contains(s, "\nwait\n") || strings.Contains(s, "<session-token>") {
		t.Error("skills/flow/verify.md still has a bare `wait` or an undefined <session-token>")
	}
}
