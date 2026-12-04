package guard

import (
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestNoLongerRunGuardsAreHidden: the dispatch-row sweeps, capture-workers and the deleted guards
// record no run any more, so their past guard_runs rows are hidden from guard health.
func TestNoLongerRunGuardsAreHidden(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"sweep-dispatch-rows", "end-stale-dispatch-rows", "capture-workers",
		"await-detached", "await-rows", "check-guard-calls", "live-store-copy", "prune-candidates",
		"recover-guard-incident", "run-detached", "run-reproducer", "smoke-keep", "test-cost", "unchanged",
		"build-slot-prompt", "check-fix-revert", "check-panel-recorded", "diff-groups", "merge-panel-findings",
		"pipeline-fix", "check-loop-dispatch", "check-finish-preflight", "check-unfinished-work",
		"refresh-main-checkout", "remove-change-worktrees", "pre-existing-failure", "implement-change",
		"verify-change", "close-task", "write-panel-diff",
		"check-dev-stack-fresh", "check-base-behind", "sync-base-behind", "sync-onto-base",
		"check-base-moved", "check-workspace-isolation",
		"break-and-prove", "throwaway-worktree", "workspace"} {
		if !slices.Contains(records.RetiredGuards, n) {
			t.Errorf("%s is not in records.RetiredGuards", n)
		}
	}
}
