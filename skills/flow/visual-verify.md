# Visual verification

Runs during `flow.verify` (`skills/flow/verify.md`) when `flow-guard check-visual-trigger` matches
`.flow/project.md`'s `ui paths` and `decision.json` does not record `visual.verify: skipped`.

## Loop

1. **Render tagged design frames.** If `design repo` is declared, run
   `flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md` (passing
   `design.md` only if present).
2. **Ensure the stack serves this worktree.** Probe the app URL; if not running, run
   `flow-guard prepare-workspace <worktree>`, export its lines, run the `create` row (**Workspace
   isolation**, `skills/flow-contracts/core.md`), start
   via `start` (else `## run`) and note that this stage started it. Never reuse a stale build (check
   `fingerprint` if declared).
3. **Capture and pair.** Run `## visual verification`'s `capture` command in the worktree (or the
   `regression checkout`'s worktree on the change branch, never its main checkout; 10-minute timeout,
   kill process group on timeout). List PNGs written under `screenshots` (`<spec>-snapshots/` for a
   spec) and pair each with the `mockups` frame whose stem matches after stripping OS/project
   suffixes. Non-zero exit, timeout, or empty output stops as a defect.
4. **Inspect with `visual-verifier`.** Dispatch one fresh read-only subagent on
   `flow-guard pair-judge visual-verifier <digest>`:

   ```text
   Role: visual-verifier
   Key: visual-verify-<k>
   <baseline pointer>
   Worktree: <abs-worktree>
   Merge-Base: <sha>
   App-URL: <url>
   Change-Root: <changeRoot>
   Pairs: <screenshot path> -> <mockup frame path>   # one line per pair
   Checklist: <skill-dir>/visual-verify.md (step 4)
   ```

   Verifier output (exact lines):

   ```text
   status: PASS | FAIL
   view: <screen> | pass | fail
   defect: <screen> | <defect> | <expected> vs <actual>   # one line per defect
   undrawn: <screen> | <missing state/element/copy>       # one line per undrawn item
   ```

   Checklist:
   - **Fidelity:** layout, alignment, proportions, colors, typography, spacing, borders, radii,
     shadows, icons, literal copy (typos included), and requested states.
   - **Real data:** no hardcoded frame values; missing fixture data is a defect.
   - **Decisions & Undrawn:** declared `## Decisions` stand; undrawn states/copy go to `designer`
     (`skills/flow/designer-brief.md`).
   - **Motions:** verify start, intermediate, and settled states (no empty/flash frame).
   - **Wire contract:** when matched `ui paths` draw nothing (DTOs/converters/filters), verify live
     API response shape and behaviour.
   - **No regressions:** inspect consumers of any changed shared component/style.
5. **Fix and re-verify.** Record verdicts, defects (`screen | defect | expected vs actual`),
   accepted departures, and withdrawals in `<changeRoot>/visual-verification.md`. Route defects to
   `skills/flow/verify.md`'s fix loop (fix shared styles/tokens/seed data at the source). Re-capture
   and re-verify with a fresh verifier until clean.
6. **Commit baselines and record verdict.** Delete and commit any task-only captures before landing.
   Commit updated baselines to `regression checkout`
   (never auto-push its main checkout) or the change branch with `--trailer "Flow-Key: flow.visual-verify"`.
   Run `flow-guard visual-verdict <worktree> pass` when all views are clean and paired, else
   `flow-guard visual-verdict <worktree> fail <screen>...`.
7. **Stop any stack step 2 started** (leave operator-started stacks alone).

## During `flow.implement`

- Tasks touching `ui paths` run step-3 capture for their spec and inspect against mockups before
  closing (perform state interactions first, assert state, keep pointer off hover targets).
- `run-verify-list` appends `## visual verification`'s `verify` row to `test` when `ui paths`
  changed and `visual.verify` is not `skipped`.

## A request's visual list (`/flow-interactive`)

Executor runs `run-verify-list <worktree> visual` and inspects frames itself under step 4's
checklist (no verifier subagent). Intended look changes are recaptured and committed before landing.
If `regression checkout` is declared, use its worktree on the change branch, never its main checkout.

## Departure sign-off

With `design repo`, dispatch `designer` (`skills/flow/designer-brief.md`) when a departure looks
intentional or a frame looks stale to rule `accept`, `defect`, or `stale` (redrawing stale frames at
a new tag). Accepted departures stand and appear in the handoff; `defect`/`stale` go to the fixer.
