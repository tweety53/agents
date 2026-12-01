# Visual verify

A green test suite does not notice a wrong fill colour or a missing border. When a change can alter
what a user sees, an agent runs the app and looks.

## When it runs

A project opts in by declaring a `## visual verification` section in its `.flow/project.md`: which
paths are UI, and the commands that run its screenshot suite. Then, per change:

- the plan review decides `required` or `skipped`
  ([Planning](planning.md#the-decision-how-it-is-built-and-reviewed));
- a guard matches the change's diff against the declared UI paths, and a diff that touches none
  skips the stage.

A project with no such section is `not configured`, and the stage never runs.

## What it does

1. **Trigger & render.** `flow-guard check-visual-trigger` matches the diff against `ui paths`.
   When `design repo` is declared, `flow-guard render-frames` renders cited tagged frames into
   `mockups`.
2. **Capture & pair.** `flow-guard visual-capture` runs the project's declared `capture` command,
   locates output screenshots, and writes side-by-side `mockup | actual` PNGs when `mockups` is
   declared.
3. **Inspect.** Multimodal vision reads every capture and side-by-side pair for visual fidelity
   (layout, alignment, colors, typography, spacing, copy, states) and non-pixel checks (model-backed
   values, missing seed data, `## Decisions`/`## Undrawn`, motions, wire contracts, frozen frames).
4. **Fix & re-verify.** Concrete defects route to the fixer loop, fixing shared-source defects at
   their source, then re-capturing and re-verifying until clean.
5. **Verdict.** Updated baselines are committed, and `flow-guard visual-verdict` stamps `PASS` (or
   `FAIL`) at `HEAD`, verified before `IN_PROGRESS` is written.

Canonical: **Visual verification** in
[`skills/flow/verify.md`](../skills/flow/verify.md) (the trigger),
[`skills/flow/visual-verify.md`](../skills/flow/visual-verify.md) (the loop) and
[`skills/flow-contracts/project-configuration-visual.md`](../skills/flow-contracts/project-configuration-visual.md)
(what a project declares).
