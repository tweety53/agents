# Visual verification

Runs during `flow.verify` (`skills/flow/verify.md`) when `flow-guard check-visual-trigger` matches
the diff against `.flow/project.md`'s `ui paths` and `decision.json` does not record
`visual.verify: skipped`. Cross-repo diffs also match via `flow-guard check-visual-trigger --repo
<repo-name> <canonical-worktree>`.

## Loop

1. **Render tagged design frames.** When `design repo` is declared, run
   `flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md` (passing
   `design.md` only when present) so cited frames exist under `mockups`.
2. **Ensure the app stack is serving the worktree's build.** Probe the app URL; if nothing answers,
   start the stack from `start` when declared, else `## run`, and record that this stage started it.
   Never reuse a stale build (check `fingerprint` when declared).
3. **Capture and pair.** Run the `## visual verification` `capture` command, `<spec>` replaced by
   the spec, in the worktree (the `regression checkout`'s worktree on the change's branch when
   declared, never its main checkout), with the `KEY=VALUE` lines `flow-guard prepare-workspace
   <worktree>` prints exported on a change branch. List every PNG it wrote under `screenshots`
   (for a spec, only under `<spec basename>-snapshots/`) and pair each with the frame under
   `mockups` its stem names — the pairing rule is **`mockups`**
   (`skills/flow-contracts/project-configuration-visual.md`). A screenshot no frame matches is
   unpaired; a capture meant to match a frame and left unpaired is misnamed, not unframed.
   The capture runs in its own process group under a 10-minute timeout; on timeout kill the whole
   process group, so a hung browser is not left running. A failed `prepare-workspace`, a non-zero
   capture exit, a timeout, an unreadable or empty `screenshots`, or a spec that wrote no PNG stops
   the stage as a defect — never a pass.
4. **Inspect each screenshot beside its frame** — an independent check: the stage dispatches one
   fresh subagent, role `visual-verifier`, key `visual-verify-<k>` (`<k>` counts this change's
   verifier dispatches from 1), its pair from `flow-guard pair-judge visual-verifier <digest-file>`
   (**Dispatch sites — the parent's closed list**, `skills/flow/implement.md`). Its prompt carries
   the two agent-baseline sentences, the report-tersely line, the `Role:` and `Key:` lines, every
   screenshot path with its paired frame path, the worktree path, the merge base, the app URL,
   the `<changeRoot>` path and this step's checklist. It reads each screenshot beside its frame (and any
   unpaired screenshot) with multimodal vision, changes nothing, and replies with each view's verdict and
   every defect as `screen | defect | expected vs actual`, which step 5 writes and routes. It checks
   both visual fidelity and non-pixel requirements:
   - **Visual fidelity:** layout, alignment, proportions, colors, typography, spacing, borders,
     radii, shadows, icons, literal copy (typos included), and requested states (empty, populated,
     interactive).
   - **No frame value without a model:** every displayed value must come from real model/store/API
     data, never hardcoded.
   - **Missing data is a defect:** an element absent because seeded/fixture data lacks it is fixed
     by adding the data, never explained away as "seed difference".
   - **Decisions and Undrawn:** check departures against `design.md`'s `## Decisions` (declared
     decisions stand) and `## Undrawn` (undrawn states or copy are drawn first via
     `skills/flow/designer-brief.md`, never invented).
   - **Motions:** for any animation, transition, or gesture added, changed, or removed, verify
     start, intermediate, and settled states — no empty/flash frame, chrome and content change
     together, removed motion shows no intermediate frame.
   - **Wire-contract check:** when matched `ui paths` are web-layer files that draw nothing (DTOs,
     converters, filters), verify the live API response shape and acceptance behaviour against
     `proposal.md` and `design.md`.
   - **Frozen verified frames:** a fix round must not regress a previously clean view; inspect
     siblings/consumers of any shared component or style changed.
   - **Task-only captures:** temporary captures taken only to verify a task are deleted and
     committed before landing.
5. **Fix concrete defects and re-verify.** From the verifier's reply, list every defect as `screen | defect | expected vs actual`
   in `<changeRoot>/visual-verification.md`, beside each view's verdict and every accepted departure
   or withdrawn item with its reason — the record the fix loop and the self-review bundle read.
   Route defects to a fixer (**The fix loop**, `skills/flow/verify.md`). Fix shared-source defects
   (styles, tokens, shared components, seed data) at their source, never by per-screen patches.
   Re-capture affected screens and re-verify with a fresh verifier (step 4, the next `<k>`) until clean (the model decides when to change approach
   or stop; no fixed round cap).
6. **Commit baselines and record verdict.** First commit any updated baselines to `regression
   checkout` (when declared; never auto-push to its main checkout) or the change branch with
   `--trailer "Flow-Key: flow.visual-verify"`. Then run `flow-guard visual-verdict <worktree> pass`
   at the resulting `HEAD` when every view is clean and every expected view captured (the step-3
   list is non-empty and, when `mockups` is declared, every capture is paired), or `flow-guard visual-verdict <worktree> fail
   <screen>...` when defects remain. A `fail` stands for its `HEAD`: `pass` at that same `HEAD` is
   refused, and only a new commit — the fix, or the baselines and `visual-verification.md` entry
   re-verification produced — lets the next verdict replace it.
7. **Stop the stack this stage started.** Stop any stack step 2 started; leave an operator-started
   stack alone.

## During `flow.implement`

- Verify views against their mockups in the task that draws them. When a task's `**Files:**` touch
  `ui paths`, run the step-3 capture for its spec and inspect the screenshots beside their frames before
  closing the task.
- A capture must be taken in the state it names: perform every interaction producing that state
  first, assert it, and keep the pointer clear of hover targets.
- `flow-guard run-verify-list`'s `test` list ends with the `## visual verification` `verify` row
  when the diff touches `ui paths` and `visual.verify` is not `skipped`.

## A request's visual list

Binds step 4 of **One request** (`skills/flow-interactive/SKILL.md`), whose `run-verify-list
<worktree> visual` run loads this section when the request's diff touches `ui paths`. The executor
dispatches no verifier: it reads the frames itself under the **Loop**'s step-4 checklist. A failure
that is the request's intended look is recaptured with `capture` and committed before landing.
Where `regression checkout` is declared, add its worktree on the change's branch first; never fall
back to its main checkout.

## Departure sign-off

When `design repo` is declared and a mockup departure appears intentional or the frame looks stale,
dispatch `designer` (`skills/flow/designer-brief.md`) to rule `accept`, `defect`, or `stale` (and
redraw stale frames at a new tag). Accepted departures stand and are listed in the handoff;
`defect` and `stale` rulings go to the fixer.
