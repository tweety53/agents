# Visual verification

Runs pre-panel on the canonical worktree (`implement.md` §4) and post-panel, scoped (`verify.md`), when `flow-guard visual-verdict -change <name> <worktree> check` exits 1 and `decision.json` does not set `visual.verify: skipped`.

## Loop

1. **Render & ensure stack:** run `flow-guard prepare-workspace --create <worktree>` (renders the change's design frames; non-zero exit stops) and export printed vars; probe app URL; if down, start via `start` (else `## run`), and note we started it. Check `fingerprint` if declared so we never read a stale build.
2. **Capture & pair:** run `## visual verification`'s `capture` in the worktree (or `regression checkout` worktree on the change branch, never main; 10m timeout, kill process group). Pair PNGs under `screenshots` with matching `mockups` frame stems (stripping OS/project suffixes). Non-zero exit, timeout, or empty output is a defect.
3. **Inspect:** dispatch fresh `Role: visual-verifier`, `Key: visual-verify-<k>` (`<k>` = highest + 1 across the change, fix runs included; `core.md` **Dispatch envelope**; read-only apart from its report) reading `skills/flow/visual/verifier.md` with `REPORT FILE: <abs-worktree>/.flow/sdd/verify-report-<key>.md`, every change worktree, merge base, app URL, `<changeRoot>`, screenshot→mockup pairs, and this checklist. When a run has more than 6 screenshot→mockup pairs across independent flows or screen groups, split into parallel `visual-verifier` dispatches grouped by flow/screen (at most ~6 pairs per dispatch, up to 3 in flight, keys `visual-verify-<k>-<batch>of<n>`), each answering the checklist for its batch and writing its own report; merge their verdicts, defects, and departures in step 4:
   - **Fidelity:** apply `skills/flow/visual/verifier.md`.
   - **Real data:** no hardcoded frame values; missing fixture data is a defect.
   - **Decisions & Undrawn:** declared `## Decisions` stand; undrawn items go to `designer` (`skills/flow/designer-brief.md`).
   - **Motions:** check start, intermediate, settled states (no flash/empty frame).
   - **Wire contract:** if matched `ui paths` draw nothing (DTOs/converters/filters), verify live API response shape and behaviour.
   - **No regressions:** inspect consumers of changed shared components/styles.
   - **Still holds** (every full or scoped verification while the latest `pair-judge/fix-<k>.md` has `## Still holds`; a completion verifier, step 4, takes only its unanswered items): one item per line there without a test, reproduced as written; a line the app cannot reproduce is `n/a — <why not observable>`.
   Verifier answers every checklist item with one line, since an unanswered item hides its defects:
   - `<item>: checked — <evidence>` (frame path, response excerpt or consumer list)
   - `<item>: n/a — <why the change diff against its base can't affect it>`
   - `<item>: not checked — <what blocked it>`

   It writes the report file and returns `status: PASS | FAIL | INCOMPLETE`, the item lines, per-view verdicts, and any defects (`expected vs actual`) or `undrawn:` items. An item that is `not checked`, missing, or `checked` without evidence is unanswered: status is `INCOMPLETE`, or `FAIL` with its defects plus an `incomplete: <items>` line when there are defects. The report's `## Verdict` section carries the lines `- status: <status>`, one `- head: <full sha>` per change worktree (its committed `HEAD`, read before inspecting), one `- clears: <key>` per earlier report beside it that is not `PASS` (a missing status included) and whose every defect and unanswered item it re-checked and found fixed, answered or accepted by the designer, and `- departures: <n>` (differences from the paired mockups, `0` when none); a completion verifier (step 4) whose items omit **Fidelity** leaves the departures line out, since flowd counts every report carrying it as a measured round.
4. **Complete, fix & re-verify:**
   - **Complete first:** with unanswered items (judge the lines yourself, whatever the status says), before the fix loop dispatch one more verifier (next `visual-verify-<k>`) for those items only, never the whole verification again; its defects join the same fix round.
   - **Still unanswered:** end `flow.verify` with `-outcome stopped` and stop with `## Question` naming the blocker.
   - Log item lines/verdicts/defects/departures in `<changeRoot>/visual-verification.md`; route defects to `verify.md`'s fix loop and re-capture/re-verify until clean.
   - A scoped re-run may mark an item its scope leaves untouched `n/a`, but not one no earlier round has `checked` or ruled `n/a` for the change diff against its base. A scoped run narrows what is checked, not what is a defect: a wrong state seen is a defect, and calling it pre-existing needs evidence from the base branch.
5. **Commit & check:** delete and commit task-only captures; commit updated baselines (to `regression checkout` worktree or change branch) with `--trailer "Flow-Key: flow.visual-verify"`; `flow-guard visual-verdict -change <name> <worktree> check` must exit 0. Only a new verifier round clears a FAIL, accepted departures included.
6. **Stop** any stack step 1 started.

## Pre-panel run & `/flow-interactive`

- In `flow.implement`: the first full verification (departure sign-off included) runs once after all tasks and `lint,test` are green. Specs interact first, assert state, pointer off hover targets. `run-verify-list` appends `verify` to `test` when `ui paths` changed and visual verify isn't skipped.
- In `/flow-interactive`: executor runs `flow-guard run-verify-list <wt> visual <change>` and inspects frames itself under step 3's checklist and returns the same item lines with its `ready:`; with an item still unanswered it ends `flow.verify` with `-outcome stopped` and stops with `## Question` naming the blocker instead. Commit intended look changes before landing.
- **Departure sign-off:** with `design repo`, dispatch `designer` (`skills/flow/designer-brief.md`) to rule `accept`, `defect`, or `stale` (redrawing stale frames at a new tag). Accepted departures stand and appear in handoff.
