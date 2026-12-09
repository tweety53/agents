package integrate

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/smoke"
)

// The self-review pass runs after land and is optional for cleanup: its
// marker is flowd's completed flow.self-review stage run, never a committed
// report (KAN-1073). The fixture's flow stub answers `flow stage completed` from
// $WORK/sr-completed, and $WORK/sr-unreachable stands in for a flowd that
// cannot answer.

// TestCommitPrintsLandNext pins commit's NEXT line: land, and no
// flow.self-review run begun.
func TestCommitPrintsLandNext(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"commit_next_land", `# --- commit_next_land ---
fixture
to_land "commit_next_land: " no-report
check "commit_next_land: NEXT names land" 'printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: flow-guard integrate-change land"'
check "commit_next_land: no self-review run begun" '! grep -q "flow.self-review" "$WORK/stages.log"'`}})
}

// TestLandRunsWithoutSelfReview pins that land on the pull request route
// pushes and records the PR with no completed flow.self-review run.
func TestLandRunsWithoutSelfReview(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"land_pr_without_self_review", `# --- land_pr_without_self_review ---
fixture
to_land "land_pr: " no-report
sut land "$WORK/a" demo --route "pull request" --pr-url "$WORK/b-worktrees/demo=https://forge.invalid/b/1" --pr-url "$WORK/a-worktrees/demo=https://forge.invalid/a/1"
check "land_pr: land exits 0 and records the PR" \
  '[ "$RC" -eq 0 ] && [ "$(jq -r "[.state, .prUrl] | join(\" \")" "$WORK/state.json")" = "IN_PROGRESS https://forge.invalid/a/1" ]'
check "land_pr: its NEXT names the self-review pass" 'printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: run the self-review pass .*waiting on the merge"'`}})
}

// TestLandMergeAndPushDoesNotCleanUp pins that merge and push lands, writes
// IN_PROGRESS and leaves the worktrees, naming the pass then cleanup.
func TestLandMergeAndPushDoesNotCleanUp(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"land_merge_keeps_worktree", `# --- land_merge_keeps_worktree ---
fixture
to_land "land_merge: " no-report
sut land "$WORK/a" demo
check "land_merge: land exits 0 with IN_PROGRESS" '[ "$RC" -eq 0 ] && [ "$(jq -r .state "$WORK/state.json")" = IN_PROGRESS ]'
check "land_merge: flowLandBase is recorded" '[ -n "$(git -C "$WORK/a-worktrees/demo" config branch.spectre/demo.flowLandBase)" ]'
check "land_merge: the worktrees stay" '[ -d "$WORK/a-worktrees/demo" ] && [ -d "$WORK/b-worktrees/demo" ]'
check "land_merge: NEXT names the pass then cleanup" 'printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: run the self-review pass .*then flow-guard integrate-change cleanup"'`}})
}

// TestReLandKeepsFirstLandBase pins that a second land leaves the recorded
// flowLandBase alone (it would otherwise become HEAD itself).
func TestReLandKeepsFirstLandBase(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"reland_keeps_base", `# --- reland_keeps_base ---
fixture
to_land "reland: " no-report
git -C "$WORK/a-worktrees/demo" config branch.spectre/demo.flowLandBase first-base
sut land "$WORK/a" demo
check "reland: flowLandBase kept" '[ "$(git -C "$WORK/a-worktrees/demo" config branch.spectre/demo.flowLandBase)" = first-base ]'`}})
}

// TestCleanupRunsWithoutSelfReview pins that a self-review pass that never
// ran does not block cleanup: no completed run still finishes, while a flowd
// that cannot answer is exit 2 and removes nothing.
func TestCleanupRunsWithoutSelfReview(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"cleanup_without_self_review", `# --- cleanup_without_self_review ---
fixture
to_land "cleanup_without_self_review: " no-report
sut land "$WORK/a" demo
touch "$WORK/sr-unreachable"
sut cleanup "$WORK/a" demo
check "cleanup_without_self_review: flowd unreachable is exit 2" '[ "$RC" -eq 2 ] && grep -q "flowd cannot say whether flow.self-review completed for demo" "$WORK/stderr"'
check "cleanup_without_self_review: nothing was removed" '[ -d "$WORK/a-worktrees/demo" ] && [ -d "$WORK/b-worktrees/demo" ]'
rm "$WORK/sr-unreachable"
sut cleanup "$WORK/a" demo
check "cleanup_without_self_review: no completed run still finishes" '[ "$RC" -eq 0 ] && [ "$(jq -r .state "$WORK/state.json")" = FINISHED ]'
check "cleanup_without_self_review: the open flow.self-review run closes skipped" 'grep -q "stage end .*-stage flow.self-review -outcome skipped" "$WORK/stages.log"'`}})
}

// TestCleanupRefusesStageWithoutPassRow pins that a completed flow.self-review
// stage with no completed self-review-<name>-pass dispatch row stops cleanup.
func TestCleanupRefusesStageWithoutPassRow(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"cleanup_no_pass_row", `# --- cleanup_no_pass_row ---
fixture
to_land "no_pass_row: " no-report
sut land "$WORK/a" demo
touch "$WORK/sr-completed"
echo '[{"key":"self-review-demo-pass","outcome":"failed"}]' >"$WORK/dispatches.json"
sut cleanup "$WORK/a" demo
check "no_pass_row: stops at self-review-report" \
  '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: self-review-report — .*self-review-demo-pass"'
check "no_pass_row: nothing was removed" '[ -d "$WORK/a-worktrees/demo" ]'`}})
}

// TestCleanupRunsAfterSelfReview pins that a completed run lets cleanup
// reach its merge check and finish.
func TestCleanupRunsAfterSelfReview(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"cleanup_runs", `# --- cleanup_runs ---
fixture
to_land "cleanup_runs: " no-report
sut land "$WORK/a" demo
touch "$WORK/sr-completed"
sut cleanup "$WORK/a" demo
check "cleanup_runs: cleanup finishes" '[ "$RC" -eq 0 ] && [ "$(jq -r .state "$WORK/state.json")" = FINISHED ]'
check "cleanup_runs: a completed flow.self-review run is not ended again" '! grep -q "stage end .*-stage flow.self-review" "$WORK/stages.log"'`}})
}

// TestLandPrintsNoInReviewTransition pins that no route's land output asks
// the parent for a Jira In Review transition.
func TestLandPrintsNoInReviewTransition(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"land_no_in_review", `# --- land_no_in_review ---
fixture
to_land "no_in_review: " no-report
for r in "merge and push" manual; do
  sut land "$WORK/a" demo --route "$r"
  check "no_in_review: $r prints no In Review" '[ "$RC" -eq 0 ] && ! printf "%s" "$OUT" | grep -q "to In Review"'
done`}})
}

// TestCommitSkipsCleanWorktreeWithoutIgnore pins that a worktree holding no
// change and not ignoring the change directory does not stop commit.
func TestCommitSkipsCleanWorktreeWithoutIgnore(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"commit_clean_unignored", `# --- commit_clean_unignored ---
fixture
printf '.superpowers/\n' >"$WORK/b/.gitignore"
g -C "$WORK/b" commit -qam "base: no changes ignore" && g -C "$WORK/b" push -q origin main
g -C "$WORK/b-worktrees/demo" reset -q --hard main
jq --arg w "$WORK/b-worktrees/demo" --arg s "$(g -C "$WORK/b" rev-parse main)" '.worktrees[$w]=$s' "$WORK/state.json" >"$WORK/state.new" && mv "$WORK/state.new" "$WORK/state.json"
sut prepare "$WORK/a" demo
sut commit "$WORK/a" demo "$WORK/a-worktrees/demo=feat(a): add work"
check "commit_clean_unignored: commit exits 0" '[ "$RC" -eq 0 ]'`}})
}

// TestCleanupSavesBeforeRemoving pins that cleanup runs `flow change save`
// itself, and that a failed save stops it before any worktree is removed.
func TestCleanupSavesBeforeRemoving(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{{"cleanup_saves", `# --- cleanup_saves ---
fixture
to_land "cleanup_saves: " no-report
sut land "$WORK/a" demo
touch "$WORK/sr-completed" "$WORK/fail-save"
sut cleanup "$WORK/a" demo
check "cleanup_saves: a failed save stops cleanup" \
  '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | grep -q "^missing: tasks.md" && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: change-save — flow change save exit 1 for demo"'
check "cleanup_saves: nothing was removed" '[ -d "$WORK/a-worktrees/demo" ] && [ -d "$WORK/b-worktrees/demo" ]'
rm "$WORK/fail-save"
sut cleanup "$WORK/a" demo
check "cleanup_saves: the re-run saves and finishes" '[ "$RC" -eq 0 ] && grep -q "^change save -C .*/a-worktrees/demo demo$" "$WORK/saves.log"'`}})
}
