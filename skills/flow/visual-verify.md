# Visual verification

Runs once pre-panel on the canonical worktree (`skills/flow/implement.md` §4, within `flow.implement`) and again post-panel, scoped, during `flow.verify` (`skills/flow/verify.md`), when `flow-guard visual-verdict -change <name> <worktree> check` exits 1 (a change worktree's UI diff has no PASS at its HEAD) and `decision.json` does not set `visual.verify: skipped`.

## Loop

1. **Render frames:** if `design repo` is declared, run `flow-guard render-frames <worktree> [<changeRoot>/plan.md] <changeRoot>/tasks.md`.
2. **Ensure stack:** probe app URL; if down, run `flow-guard prepare-workspace --create <worktree>`, export printed vars, start via `start` (else `## run`), and note we started it. Check `fingerprint` if declared so we never read a stale build.
3. **Capture & pair:** run `## visual verification`'s `capture` in the worktree (or `regression checkout` worktree on the change branch, never main; 10m timeout, kill process group). Pair PNGs under `screenshots` with matching `mockups` frame stems (stripping OS/project suffixes). Non-zero exit, timeout, or empty output is a defect.
4. **Inspect:** dispatch fresh `Role: visual-verifier`, `Key: visual-verify-<k>` (`core.md` **Dispatch envelope**; read-only apart from its report) with `REPORT FILE: <abs-worktree>/.flow/sdd/verify-report-<key>.md`, worktree, merge base, app URL, `<changeRoot>`, screenshot→mockup pairs, and this checklist. When a run has more than 6 screenshot→mockup pairs across independent flows or screen groups, split into parallel `visual-verifier` dispatches grouped by flow/screen (at most ~6 pairs per dispatch, up to 3 in flight, keys `visual-verify-<k>-<batch>`), each answering the checklist for its batch and writing its own report; merge their verdicts, defects, and departures in step 5:
   - **Fidelity:** layout, alignment, proportions, colors, typography, spacing, borders, radii, shadows, icons, literal copy (typos included), requested states.
   - **Real data:** no hardcoded frame values; missing fixture data is a defect.
   - **Decisions & Undrawn:** declared `## Decisions` stand; undrawn items go to `designer` (`skills/flow/designer-brief.md`).
   - **Motions:** check start, intermediate, settled states (no flash/empty frame).
   - **Wire contract:** if matched `ui paths` draw nothing (DTOs/converters/filters), verify live API response shape and behaviour.
   - **No regressions:** inspect consumers of changed shared components/styles.
   - **Still holds** (every full or scoped verification while the latest `pair-judge/fix-<k>.md` has `## Still holds`; a completion verifier, step 5, takes only its unanswered items): one item per line there without a test, reproduced as written; a line the app cannot reproduce is `n/a — <why not observable>`.
   Verifier answers every checklist item with one line, since an unanswered item hides its defects:
   - `<item>: checked — <evidence>` (frame path, response excerpt or consumer list)
   - `<item>: n/a — <why the change diff against its base can't affect it>`
   - `<item>: not checked — <what blocked it>`

   It writes the report file and returns `status: PASS | FAIL | INCOMPLETE`, the item lines, per-view verdicts, and any defects (`expected vs actual`) or `undrawn:` items. An item that is `not checked`, missing, or `checked` without evidence is unanswered: status is `INCOMPLETE`, or `FAIL` with its defects plus an `incomplete: <items>` line when there are defects. The report's `## Verdict` section carries the line `- departures: <n>` (differences from the paired mockups, `0` when none), which flowd parses; a completion verifier (step 5) whose items omit **Fidelity** leaves the line out, since flowd counts every report carrying it as a measured round.
5. **Complete, fix & re-verify:**
   - **Complete first:** with unanswered items (judge the lines yourself, whatever the status says), before the fix loop dispatch one more verifier (next `visual-verify-<k>`) for those items only, never the whole verification again; its defects join the same fix round.
   - **Still unanswered:** end `flow.verify` with `-outcome stopped` and stop with `## Question` naming the blocker; never record `visual-verdict pass`.
   - Log item lines/verdicts/defects/departures in `<changeRoot>/visual-verification.md`; route defects to `verify.md`'s fix loop and re-capture/re-verify until clean.
   - A scoped re-run may mark an item its scope leaves untouched `n/a`, but not one no earlier round has `checked` or ruled `n/a` for the change diff against its base. A scoped run narrows what is checked, not what is a defect: a wrong state seen is a defect, and calling it pre-existing needs evidence from the base branch.
6. **Commit & record:** delete and commit task-only captures; commit updated baselines (to `regression checkout` worktree or change branch) with `--trailer "Flow-Key: flow.visual-verify"`; run `flow-guard visual-verdict -change <name> <worktree> pass` (or `fail <screen>...`) with the canonical worktree; it stamps every worktree the check covers, so never stamp one repo by hand.
7. **Stop** any stack step 2 started.

## Pre-panel run & `/flow-interactive`

- In `flow.implement`: implementers neither start the stack nor capture; the first full verification (departure sign-off included) runs once after all tasks and `lint,test` are green, before the panel. Specs interact first, assert state, pointer off hover targets. `run-verify-list` appends `verify` to `test` when `ui paths` changed and visual verify isn't skipped.
- In `/flow-interactive`: executor runs `flow-guard run-verify-list <wt> visual <change>` and inspects frames itself under step 4's checklist and returns the same item lines with its `ready:`; with an item still unanswered it ends `flow.verify` with `-outcome stopped` and stops with `## Question` naming the blocker instead, never recording `visual-verdict pass`. Commit intended look changes before landing.
- **Departure sign-off:** with `design repo`, dispatch `designer` (`skills/flow/designer-brief.md`) to rule `accept`, `defect`, or `stale` (redrawing stale frames at a new tag). Accepted departures stand and appear in handoff.
