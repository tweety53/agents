package gitops

import (
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rcwFlowStub puts a `flow` on PATH (found, never run) whose `change file`
// for each of files answers rcs[i], so the save gate reads flowd's answer
// from it.
func rcwFlowStub(t *testing.T, fx *rcwFx, files []string, rcs []int) {
	t.Helper()
	bin := fx.dir + "/bin"
	onPath(t, bin+"/flow")
	fx.vars = map[string]string{"PATH": bin}
	for i, f := range files {
		fx.answers[bin+"/flow change file -C "+fx.wt+" demo "+f] = code(rcs[i])
	}
}

// TestRemoveChangeWorktreesRefusesBeforeTheSave: a worktree holding the
// change's plan, which flowd has not saved, is refused exit 1 with nothing
// removed — the plan's only copy would go with the worktree.
func TestRemoveChangeWorktreesRefusesBeforeTheSave(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	guardtest.WriteFile(t, fx.wt+"/spectre/changes/demo/tasks.md", "- [x] 1. done\n")
	rcwFlowStub(t, fx, []string{"tasks.md"}, []int{1})
	rc, out, errb := fx.run(t)
	if rc != 1 || !strings.Contains(errb, "flow change save demo has not run") {
		t.Fatalf("exit %d, want 1 naming the missing save\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	if out != "" {
		t.Errorf("stdout %q, want nothing — the gate precedes every check", out)
	}
	fx.assertUntouched(t)
	fx.f.wantReason(t, "change-not-saved")
}

// TestRemoveChangeWorktreesRefusesWhenFlowdCannotAnswer: `flow change file`
// exiting 2 leaves the save unknown, so the gate refuses exit 2 with nothing
// removed.
func TestRemoveChangeWorktreesRefusesWhenFlowdCannotAnswer(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	guardtest.WriteFile(t, fx.wt+"/spectre/changes/demo/tasks.md", "- [x] 1. done\n")
	rcwFlowStub(t, fx, []string{"tasks.md"}, []int{2})
	rc, out, errb := fx.run(t)
	if rc != 2 || !strings.Contains(errb, "cannot tell whether flow change save demo has run") {
		t.Fatalf("exit %d, want 2 naming the unknown save\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
	fx.assertUntouched(t)
}

// TestRemoveChangeWorktreesRefusesAnUnsavedBundle: flowd holding the plan
// but not the self-review bundle the worktree holds -- a save that failed
// on its second write -- still refuses, naming the bundle.
func TestRemoveChangeWorktreesRefusesAnUnsavedBundle(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	guardtest.WriteFile(t, fx.wt+"/spectre/changes/demo/tasks.md", "- [x] 1. done\n")
	guardtest.WriteFile(t, fx.wt+"/.superpowers/sdd/demo/self-review-context.md", "bundle\n")
	rcwFlowStub(t, fx, []string{"tasks.md", "self-review-context.md"}, []int{0, 1})
	rc, _, errb := fx.run(t)
	if rc != 1 || !strings.Contains(errb, "self-review-context.md") {
		t.Fatalf("exit %d, want 1 naming the unsaved bundle\nstderr:\n%s", rc, errb)
	}
	fx.assertUntouched(t)
}

// TestRemoveChangeWorktreesTreatsTheIgnoredPlanAsExpected: once flowd holds
// the save, the worktree holding the plan and the bundle is removed.
func TestRemoveChangeWorktreesTreatsTheIgnoredPlanAsExpected(t *testing.T) {
	t.Parallel()
	fx := rcwNewFx(t)
	guardtest.WriteFile(t, fx.wt+"/spectre/changes/demo/tasks.md", "- [x] 1. done\n")
	guardtest.WriteFile(t, fx.wt+"/.superpowers/sdd/demo/self-review-context.md", "bundle\n")
	rcwFlowStub(t, fx, []string{"tasks.md", "self-review-context.md"}, []int{0, 0})
	rc, out, errb := fx.run(t)
	if rc != 0 || !fx.f.called(g(fx.repo, "worktree", "remove", "--force", fx.wt)) {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", rc, out, errb)
	}
}
