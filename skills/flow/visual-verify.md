# Visual verification

Runs during `flow.verify` (`skills/flow/verify.md`) when `flow-guard check-visual-trigger` matches `ui paths` and `decision.json` does not set `visual.verify: skipped`.

## Loop

1. **Render frames:** if `design repo` is declared, run `flow-guard render-frames <worktree> [<changeRoot>/plan.md] <changeRoot>/tasks.md`.
2. **Ensure stack:** probe app URL; if down, run `flow-guard prepare-workspace --create <worktree>`, export printed vars, start via `start` (else `## run`), and note we started it. Check `fingerprint` if declared so we never read a stale build.
3. **Capture & pair:** run `## visual verification`'s `capture` in the worktree (or `regression checkout` worktree on the change branch, never main; 10m timeout, kill process group). Pair PNGs under `screenshots` with matching `mockups` frame stems (stripping OS/project suffixes). Non-zero exit, timeout, or empty output is a defect.
4. **Inspect:** dispatch fresh read-only `Role: visual-verifier`, `Key: visual-verify-<k>` (`core.md` **Dispatch envelope**) with worktree, merge base, app URL, `<changeRoot>`, screenshot→mockup pairs, and this checklist:
   - **Fidelity:** layout, alignment, proportions, colors, typography, spacing, borders, radii, shadows, icons, literal copy (typos included), requested states.
   - **Real data:** no hardcoded frame values; missing fixture data is a defect.
   - **Decisions & Undrawn:** declared `## Decisions` stand; undrawn items go to `designer` (`skills/flow/designer-brief.md`).
   - **Motions:** check start, intermediate, settled states (no flash/empty frame).
   - **Wire contract:** if matched `ui paths` draw nothing (DTOs/converters/filters), verify live API response shape and behaviour.
   - **No regressions:** inspect consumers of changed shared components/styles.
   Verifier returns `status: PASS | FAIL`, per-view verdicts, and any defects (`expected vs actual`) or `undrawn:` items.
5. **Fix & re-verify:** log verdicts/defects/departures in `<changeRoot>/visual-verification.md`; route defects to `verify.md`'s fix loop and re-capture/re-verify until clean.
6. **Commit & record:** delete and commit task-only captures; commit updated baselines (to `regression checkout` worktree or change branch) with `--trailer "Flow-Key: flow.visual-verify"`; run `flow-guard visual-verdict <worktree> pass` (or `fail <screen>...`).
7. **Stop** any stack step 2 started.

## During `flow.implement` & `/flow-interactive`

- In `flow.implement`: tasks touching `ui paths` capture and inspect their spec against mockups before closing (interact first, assert state, pointer off hover targets). `run-verify-list` appends `verify` to `test` when `ui paths` changed and visual verify isn't skipped.
- In `/flow-interactive`: executor runs `flow-guard run-verify-list <wt> visual` and inspects frames itself under step 4's checklist (no verifier subagent); commit intended look changes before landing.
- **Departure sign-off:** with `design repo`, dispatch `designer` (`skills/flow/designer-brief.md`) to rule `accept`, `defect`, or `stale` (redrawing stale frames at a new tag). Accepted departures stand and appear in handoff.
