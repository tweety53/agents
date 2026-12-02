package guard

import (
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/integrate"
	"github.com/tweety53/agents/stats/internal/records"
)

// inProcessGuards are the guards that are no guard.Registry key: each runs only in process from
// its one caller, and the tests reach it through runGuard by its former name.
var inProcessGuards = map[string]core.Func{
	"check-main-checkout-drift": integrate.CheckMainCheckoutDrift, // integrate-change prepare
}

func TestInProcessGuardsAreUnregistered(t *testing.T) {
	t.Parallel()
	for n := range inProcessGuards {
		if _, ok := Registry[n]; ok {
			t.Errorf("%s is a guard.Registry key; it runs in process only", n)
		}
	}
}

// TestNoLongerRunGuardsAreHidden: the dispatch-row sweeps, capture-workers and the deleted guards
// record no run any more, so their past guard_runs rows are hidden from guard health.
func TestNoLongerRunGuardsAreHidden(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"sweep-dispatch-rows", "end-stale-dispatch-rows", "capture-workers",
		"await-detached", "await-rows", "check-guard-calls", "live-store-copy", "prune-candidates",
		"recover-guard-incident", "run-detached", "run-reproducer", "smoke-keep", "test-cost", "unchanged",
		"build-slot-prompt", "check-fix-revert", "check-panel-recorded", "diff-groups", "merge-panel-findings",
		"pipeline-fix", "check-loop-dispatch", "check-finish-preflight", "check-unfinished-work",
		"refresh-main-checkout", "remove-change-worktrees"} {
		if !slices.Contains(records.RetiredGuards, n) {
			t.Errorf("%s is not in records.RetiredGuards", n)
		}
	}
}
