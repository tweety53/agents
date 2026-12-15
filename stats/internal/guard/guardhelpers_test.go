package guard

import (
	"slices"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
)

// TestGuardHelpersAreRegistryKeys pins records.GuardHelpers to Registry:
// every helper the guard-health view leaves out must be a real flow-guard
// command, so a renamed or removed command cannot linger in the set.
func TestGuardHelpersAreRegistryKeys(t *testing.T) {
	t.Parallel()
	if len(records.GuardHelpers) == 0 {
		t.Fatal("records.GuardHelpers is empty")
	}
	for _, name := range records.GuardHelpers {
		if _, ok := Registry[name]; !ok {
			t.Errorf("records.GuardHelpers entry %q is not a guard.Registry key", name)
		}
	}
}

// TestNoLongerRunGuardsAreHidden: a guard that no longer runs is in
// records.RetiredGuards, so its past guard_runs rows are hidden from guard
// health.
func TestNoLongerRunGuardsAreHidden(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"sweep-dispatch-rows", "capture-workers", "await-detached", "check-finish-preflight",
		"refresh-main-checkout", "remove-change-worktrees", "implement-change", "verify-change", "close-task",
		"check-base-moved", "break-and-prove", "throwaway-worktree"} {
		if !slices.Contains(records.RetiredGuards, n) {
			t.Errorf("%s is not in records.RetiredGuards", n)
		}
	}
}

// TestReasonKeepsDistinctIDsInFirstSeenOrder pins Reason's contract: distinct
// ids in first-seen order, safe under concurrent calls, a copy out of IDs,
// and a no-op on an Env with no collector.
func TestReasonKeepsDistinctIDsInFirstSeenOrder(t *testing.T) {
	t.Parallel()
	r := &core.Reasons{}
	env := core.Env{Reasons: r}
	core.Reason(env, "b")
	core.Reason(env, "a")
	core.Reason(env, "b")
	if got := r.IDs(); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("IDs() = %q, want [b a]", got)
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			core.Reason(env, "c")
		}()
	}
	wg.Wait()
	want := []string{"b", "a", "c"}
	got := r.IDs()
	if !slices.Equal(got, want) {
		t.Fatalf("IDs() after concurrent calls = %q, want %q", got, want)
	}
	_ = append(got[:1], "z")
	if again := r.IDs(); !slices.Equal(again, want) {
		t.Errorf("IDs() after mutating the returned slice = %q, want %q", again, want)
	}
	core.Reason(core.Env{}, "x")
}
