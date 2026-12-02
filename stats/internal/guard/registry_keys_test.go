package guard

import (
	"maps"
	"slices"
	"testing"
)

// registryKeys is every guard name flow-guard answers. The guards live in
// guard's subpackages, each registering its own from init(); guard imports
// every one of them, so a subpackage this package stops importing — or a
// registration lost in a move — drops its names from guard.Registry and
// fails here.
var registryKeys = []string{
	"break-and-prove", "build-slot-prompt",
	"check-base-behind", "check-dev-stack-fresh", "check-finish-preflight", "check-fix-revert",
	"check-panel-recorded", "check-unfinished-work", "check-visual-trigger",
	"close-task", "diff-groups", "hook",
	"implement-change", "integrate-change", "kickoff-worktree",
	"merge-panel-findings", "pair-judge",
	"plan-check", "pre-existing-failure", "prepare-workspace", "project-get",
	"refresh-main-checkout", "remove-change-worktrees", "render-frames", "resolve-base-branch",
	"review-decide",
	"run-verify-list", "stop-worktree-processes", "sync-base-behind", "sync-onto-base",
	"throwaway-worktree", "verify-change", "visual-capture", "visual-verdict",
	"workspace", "workspace-remove", "write-panel-diff",
}

func TestRegistryKeySet(t *testing.T) {
	t.Parallel()
	got := slices.Sorted(maps.Keys(Registry))
	if !slices.Equal(got, registryKeys) {
		t.Errorf("guard.Registry keys = %q\nwant %q", got, registryKeys)
	}
}
