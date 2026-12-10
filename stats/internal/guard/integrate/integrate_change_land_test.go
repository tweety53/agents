package integrate

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/smoke"
)

// The land and cleanup cases of integrate-change's former bash
// harness, run as integrate_change_test.go runs the happy path.
func TestIntegrateChangeLandCleanup(t *testing.T) {
	smoke.Heavy(t)
	icRunCases(t, []icCaseDef{
		{"clean_worktree_skipped", `# --- clean_worktree_skipped: a worktree at its merge base is neither pushed nor landed ---
fixture
g -C "$WORK/b-worktrees/demo" reset -q --hard main
to_land "clean_worktree_skipped: "
check "clean_worktree_skipped: commit prints CLEAN for b" 'printf "%s\n" "$OUT" | grep -q "^CLEAN: $WORK/b-worktrees/demo"'
sut land "$WORK/a" demo
check "clean_worktree_skipped: land exits 0" '[ "$RC" -eq 0 ]'
check "clean_worktree_skipped: a landed" 'git --git-dir="$WORK/a-origin.git" log --format=%s main | grep -qF "feat(a): do the work"'
check "clean_worktree_skipped: b has no empty branch on its remote" '! git --git-dir="$WORK/b-origin.git" rev-parse -q --verify refs/heads/spectre/demo'
check "clean_worktree_skipped: nothing replayed onto b's base" '[ "$(git --git-dir="$WORK/b-origin.git" log --format=%s main | wc -l | tr -d " ")" = 1 ]'
sut cleanup "$WORK/a" demo
check "clean_worktree_skipped: cleanup still removes both worktrees" '[ "$RC" -eq 0 ] && [ ! -d "$WORK/a-worktrees/demo" ] && [ ! -d "$WORK/b-worktrees/demo" ]'`},
		{"all_clean_land", `# --- all_clean_land: every worktree skipped still records IN_PROGRESS and prints NEXT ---
fixture
for r in a b; do g -C "$WORK/$r-worktrees/demo" reset -q --hard main; done
sut prepare "$WORK/a" demo
touch "$WORK/sr-completed"
sut land "$WORK/a" demo
check "all_clean_land: land exits 0 with IN_PROGRESS and NEXT" '[ "$RC" -eq 0 ] && [ "$(jq -r .state "$WORK/state.json")" = IN_PROGRESS ] && printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: run the self-review pass"'`},
		{"dirty_at_base_not_skipped", `# --- dirty_at_base_not_skipped: a dirty tree at HEAD==mb is still processed ---
fixture
g -C "$WORK/b-worktrees/demo" reset -q --hard main
printf 'dirty\n' >"$WORK/b-worktrees/demo/work-b.txt"
sut prepare "$WORK/a" demo
sut commit "$WORK/a" demo "$WORK/a-worktrees/demo=feat(a): do the work" "$WORK/b-worktrees/demo=feat(b): do the work"
check "dirty_at_base_not_skipped: no CLEAN line for b" '! printf "%s\n" "$OUT" | grep -q "^CLEAN: $WORK/b-worktrees/demo"'`},
		{"rebase_lint_land", `# --- rebase_lint_land: land's re-sync after a rejected push runs the list ---
fixture
sut prepare "$WORK/a" demo
[ "$RC" -eq 0 ] || halt prepare
printf '\n## integrate run\n\nnarrative\n' >>"$WORK/a-worktrees/demo/spectre/changes/demo/narrative.md"
sut commit "$WORK/a" demo "$WORK/a-worktrees/demo=feat(a): do the work" "$WORK/b=feat(b): do the work"
[ "$RC" -eq 0 ] || halt commit
touch "$WORK/sr-completed"
printf '\n## lint\n\n` + "`" + `` + "`" + `` + "`" + `bash\necho land-lint-output; exit 1\n` + "`" + `` + "`" + `` + "`" + `\n' >>"$WORK/a/.flow/project.md"
g -C "$WORK/a" add .flow/project.md && g -C "$WORK/a" commit -qm "base: lint list" && g -C "$WORK/a" push -q origin main
sut land "$WORK/a" demo
check "rebase_lint_land: land stops at rebase-lint naming what was already pushed" 'printf "%s" "$OUT" | tail -1 | grep -q "^STOP: rebase-lint — already pushed: none; the ## lint list failed on $WORK/a-worktrees/demo"'
check "rebase_lint_land: the list's own output is relayed" 'printf "%s" "$OUT" | grep -q "land-lint-output"'
check "rebase_lint_land: a was not pushed to its base" '[ "$(git --git-dir="$WORK/a-origin.git" log --format=%s main -1)" = "base: lint list" ]'`},
		{"lint_at_head_land", `# --- lint_at_head_land: merge and push runs the ## lint list on a HEAD no green list stamped ---
fixture
printf '\n## lint\n\n` + "`" + `` + "`" + `` + "`" + `bash\necho head-lint-output; exit 1\n` + "`" + `` + "`" + `` + "`" + `\n' >>"$WORK/a-worktrees/demo/.flow/project.md"
g -C "$WORK/a-worktrees/demo" commit -qam "feat: a lint list that fails"
to_land "lint_at_head_land: "
sut land "$WORK/a" demo
check "lint_at_head_land: land stops at rebase-lint before a reaches its base" 'printf "%s" "$OUT" | tail -1 | grep -q "^STOP: rebase-lint — already pushed: none; the ## lint list failed on $WORK/a-worktrees/demo"'
check "lint_at_head_land: the list's own output is relayed" 'printf "%s" "$OUT" | grep -q "head-lint-output"'
check "lint_at_head_land: a was not pushed to its base" '! git --git-dir="$WORK/a-origin.git" log --format=%s main | grep -qF "feat(a): do the work"'`},
		{"push_rejected_once_land", `# --- push_rejected_once_land: a rejected push onto the base re-syncs and pushes once more ---
fixture
to_land "push_rejected_once_land: "
printf '#!/bin/sh\nwhile read o n r; do\n  if [ "$r" = refs/heads/main ] && [ ! -e once ]; then touch once; echo non-fast-forward >&2; exit 1; fi\ndone\n' >"$WORK/a-origin.git/hooks/pre-receive"
chmod +x "$WORK/a-origin.git/hooks/pre-receive"
sut land "$WORK/a" demo
check "push_rejected_once_land: land exits 0" '[ "$RC" -eq 0 ]'
check "push_rejected_once_land: the rejection is re-synced once" '[ "$(printf "%s\n" "$OUT" | grep -c "^PUSH-REJECTED: $WORK/a-worktrees/demo")" = 1 ]'
check "push_rejected_once_land: a reached its base" 'git --git-dir="$WORK/a-origin.git" log --format=%s main | grep -qF "feat(a): do the work"'`},
		{"retry_sync_conflict_land", `# --- retry_sync_conflict_land: the re-sync after a rejected push conflicts ---
fixture
to_land "retry_sync_conflict_land: "
g -C "$WORK/a" switch -q -c moved && printf 'base side\n' >"$WORK/a/work-a.txt" && g -C "$WORK/a" add work-a.txt && g -C "$WORK/a" commit -qm "base: work-a" && g -C "$WORK/a" push -q origin moved && g -C "$WORK/a" switch -q main
printf '#!/bin/sh\nwhile read o n r; do\n  if [ "$r" = refs/heads/main ]; then env -u GIT_QUARANTINE_PATH git update-ref refs/heads/main refs/heads/moved; echo non-fast-forward >&2; exit 1; fi\ndone\n' >"$WORK/a-origin.git/hooks/pre-receive"
chmod +x "$WORK/a-origin.git/hooks/pre-receive"
sut land "$WORK/a" demo
check "retry_sync_conflict_land: land stops at sync-conflict" '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: sync-conflict — .*git rebase --continue.*then re-run land"'`},
		{"retry_sync_failed_land", `# --- retry_sync_failed_land: the re-sync after a rejected push cannot start ---
fixture
to_land "retry_sync_failed_land: "
g -C "$WORK/a" switch -q -c moved && printf 'other\n' >"$WORK/a/other.txt" && g -C "$WORK/a" add other.txt && g -C "$WORK/a" commit -qm "base: other" && g -C "$WORK/a" push -q origin moved && g -C "$WORK/a" switch -q main
printf '#!/bin/sh\nwhile read o n r; do\n  if [ "$r" = refs/heads/main ]; then env -u GIT_QUARANTINE_PATH git update-ref refs/heads/main refs/heads/moved; echo dirty >>"%s/a-worktrees/demo/work-a.txt"; echo non-fast-forward >&2; exit 1; fi\ndone\n' "$WORK" >"$WORK/a-origin.git/hooks/pre-receive"
chmod +x "$WORK/a-origin.git/hooks/pre-receive"
sut land "$WORK/a" demo
check "retry_sync_failed_land: land stops at sync-failed" '[ "$RC" -ne 0 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: sync — git rebase origin/main did not start in $WORK/a-worktrees/demo"'`},
		{"gh_open_merged", `# --- gh_open_merged ---
fixture
printf '#!/usr/bin/env bash\n[ "$1 $2" = "pr view" ] && { echo OPEN; exit 0; }\nexit 1\n' >"$WORK/bin/gh"
chmod +x "$WORK/bin/gh"
jq -c '.prUrl = "https://forge.invalid/pr/1"' "$WORK/state.json" >"$WORK/state.tmp" && mv "$WORK/state.tmp" "$WORK/state.json"
to_land "gh_open_merged: "
sut land "$WORK/a" demo
sut cleanup "$WORK/a" demo
check "gh_open_merged: cleanup runs to the Finished handoff" '[ "$RC" -eq 0 ] && printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: print the Finished handoff"'
check "gh_open_merged: the record is FINISHED" '[ "$(jq -r .state "$WORK/state.json")" = FINISHED ]'`},
		{"ignored_files", `# --- ignored_files ---
fixture
for r in a b; do
  printf 'secret.txt\n' >>"$WORK/$r/.git/info/exclude"
  printf 'ignored\n' >"$WORK/$r-worktrees/demo/secret.txt"
done
to_land "ignored_files: "
sut land "$WORK/a" demo
sut cleanup "$WORK/a" demo
check "ignored_files: ignored files go with the worktrees, never asked about" \
  '[ "$RC" -eq 0 ] && [ ! -d "$WORK/a-worktrees/demo" ] && [ ! -d "$WORK/b-worktrees/demo" ] && [ "$(jq -r .state "$WORK/state.json")" = FINISHED ]'`},
		{"cleanup_failure", `# --- cleanup_failure ---
fixture
to_land "cleanup_failure: "
printf 'dirty\n' >>"$WORK/b-worktrees/demo/base.txt"
sut land "$WORK/a" demo
sut cleanup "$WORK/a" demo
check "cleanup_failure: a refused removal stops at STOP: worktree-cleanup" \
  '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: worktree-cleanup — remove-change-worktrees exit 1 for $WORK/b "'
check "cleanup_failure: b's worktree is left alone" '[ -f "$WORK/b-worktrees/demo/base.txt" ]'
g -C "$WORK/b-worktrees/demo" checkout -q -- base.txt
sut cleanup "$WORK/a" demo
check "cleanup_failure: the re-run removes b and writes FINISHED" \
  '[ "$RC" -eq 0 ] && [ ! -d "$WORK/b-worktrees/demo" ] && [ "$(jq -r .state "$WORK/state.json")" = FINISHED ]'`},
		{"pr_url", `# --- pr_url ---
fixture
printf '#!/usr/bin/env bash\necho "gh: no forge" >&2\nexit 1\n' >"$WORK/bin/gh"
chmod +x "$WORK/bin/gh"
to_land "pr_url: "
sut land "$WORK/a" demo --route "pull request"
check "pr_url: no usable gh stops at STOP: pr for a first" \
  '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: pr — no usable gh for $WORK/a-worktrees/demo "'
sut land "$WORK/a" demo --route "pull request" --pr-url "$WORK/a-worktrees/demo=https://forge.invalid/a/1"
check "pr_url: a's answer does not answer for b" \
  '[ "$RC" -eq 1 ] && printf "%s" "$OUT" | tail -1 | grep -q "^STOP: pr — no usable gh for $WORK/b-worktrees/demo "'
sut land "$WORK/a" demo --route "pull request" --pr-url "$WORK/b-worktrees/demo=https://forge.invalid/b/1" --pr-url "$WORK/a-worktrees/demo=https://forge.invalid/a/1"
check "pr_url: with both answered, IN_PROGRESS records the canonical PR" \
  '[ "$RC" -eq 0 ] && [ "$(jq -r "[.state, .prUrl] | join(\" \")" "$WORK/state.json")" = "IN_PROGRESS https://forge.invalid/a/1" ]'
check "pr_url: the pull-request NEXT ends flow.self-review before the run 1 handoff" \
  'printf "%s" "$OUT" | tail -1 | grep -q "^NEXT: run the self-review pass .*, end flow.self-review completed, then print the run 1 handoff"'
printf '#!/usr/bin/env bash\n[ "$1 $2" = "pr view" ] && { echo "https://forge.invalid/$(basename "$(dirname "$PWD")")/9"; exit 0; }\nexit 1\n' >"$WORK/bin/gh"
sut land "$WORK/a" demo --route "pull request"
check "pr_url: a re-run with the canonical PR recorded still finds b's own PR" \
  '[ "$RC" -eq 0 ] && printf "%s\n" "$OUT" | grep -q "^PR: https://forge.invalid/b-worktrees/9"'`},
		{"refresh_on_recorded_base", `# --- refresh_on_recorded_base ---
fixture
g -C "$WORK/a" push -q origin main:refs/heads/feature/x
g -C "$WORK/a" checkout -q -b feature/x --track origin/feature/x
g -C "$WORK/a-worktrees/demo" config branch.spectre/demo.flowBase feature/x
sut prepare "$WORK/a" demo
check "refresh_on_recorded_base: a clean main checkout on its recorded base passes prepare unswitched" \
  '[ "$RC" -eq 0 ] && [ "$(git -C "$WORK/a" branch --show-current)" = feature/x ] && ! printf "%s" "$OUT" | grep -q "^DRIFT-SWITCHED:"'
to_land "refresh_on_recorded_base: "
sut land "$WORK/a" demo
sut cleanup "$WORK/a" demo
check "refresh_on_recorded_base: a's main checkout on its recorded base is refreshed, not refused" \
  'printf "%s\n" "$OUT" | grep -qE "^REFRESH-(DONE|CURRENT): $WORK/a( |\$)" && ! printf "%s\n" "$OUT" | grep -q "^REFRESH-REFUSED: $WORK/a "'
sut cleanup "$WORK/a" demo
check "refresh_on_recorded_base: a cleanup re-run after worktree removal still refreshes onto feature/x" \
  'printf "%s\n" "$OUT" | grep -qE "^REFRESH-(DONE|CURRENT): $WORK/a( |\$)" && ! printf "%s\n" "$OUT" | grep -q "^REFRESH-REFUSED: $WORK/a "'`},
	})
}
