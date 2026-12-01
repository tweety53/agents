# Project configuration — visual verification

The `## visual verification` section of **Project configuration** (`skills/flow-contracts/project-configuration.md`).

## visual verification

**How a `## visual verification` section is written.** One settings table, then one commands table,
and nothing else in the section is read — prose beside them is for the reader, exactly as
`## workspace isolation` above. **Declare the section at most once**: a file carrying the
`## visual verification` heading twice is an ambiguous declaration, not a merge, and neither table
is read.

The settings table's header folds to `setting|value` before it is compared — case and internal
whitespace do not matter, so `| setting | VALUE |` matches as readily as `| Setting | Value |`, but
the two columns and their order do. **Its `Setting` vocabulary is closed**: a name outside the nine
rows below is reported and its row dropped, never silently ignored.

| Setting | Required | Meaning |
|---------|----------|---------|
| `ui paths` | yes | Comma-separated globs, relative to each app root in `## apps`. A run whose diff matches none of them skips the `flow.verify` stage. |
| `screenshots` | yes | The root beneath which `verify` and `capture` write PNGs, **searched recursively rather than joined with a filename** — relative to the regression checkout when one is declared, otherwise to the project root. A capture spec lands its PNGs in its own nested snapshot directory, a different one for every spec, so no single leaf path is correct for both the baseline suite and an arbitrary capture; naming the root instead is. |
| `regression checkout` | no | Absolute path to the repository the capture specs and their PNGs are committed to. **Absent means they are committed to the change's own branch instead.** When this same repository is also declared in `## apps`, its root follows that table's own rule — **Roots in `## apps` are main checkouts** above — resolving to the change's apply worktree there rather than the main checkout; a `regression checkout` with no matching `## apps` row resolves the same way — to a worktree of that repository on the change's branch when one exists, otherwise the main checkout. |
| `regression repo` | only with `regression checkout` | The remote URL that checkout's real `origin` must equal — **an identity assertion, never an authorisation.** The visual-verify step pushes nothing; integrate's push carries a worktree commit, see below. |
| `mockups` | no | Directory holding one `<frame id>.png` per drawn frame, relative to the project root. Declared, it enables the compose step of `flow.verify` for any capture spec carrying a `<spec>.mockups` sidecar; absent, the stage composes nothing and reports `mockups: not declared`. |
| `mockup frame` | no | `scale=<int> status=<px> border=<px> [bare]`: the mockup PNGs' scale factor, the status-line height and the border width, the last two in logical px; the optional word `bare` marks a device render with no page around it, cropped by the border on every side and the status line on top, with no bottom search. Declared, the compose step crops each frame to its content area — the sides and the top from these values, the bottom found per frame as the first row below the status line every one of whose pixels between the borders equals the page colour at (0, 0) — and reports a capture whose size differs from the cropped frame as a finding rather than composing it. Absent, frames compose at native size, uncropped, with no size check. A `<spec>.mockups` sidecar's `frame <geometry>` or `frame none` lines override this value, each for the pairs below it until the next, `none` composing them at native size, uncropped. |
| `design repo` | no | `<clone path> <remote>`: the design repository `flow-guard render-frames` renders tagged frames from; `flow-guard design-repo <worktree>` prints the row. The clone's real `origin` must equal `<remote>` — the same identity assertion as `regression repo`'s. |
| `preflight apps` | no | Comma-separated `<app-root>=<url>` cells: the apps `flow-guard visual-verify-pass prepare` pre-flights and probes for this worktree when no `--app` names it, `<app-root>` relative to the worktree and `<url>` with each `${VAR}` replaced from `flow-guard prepare-workspace`'s output and `<name>` with the change name; a pair whose root does not exist is dropped. Absent means `--app` is required. |
| `tolerance` | no | `<n>px at <k>x`: the length tolerance `flow-guard visual-verify-pass measure` flags by, `<n>` in capture pixels and `<k>` the capture scale it is stated at — `2px at 2x` is 1dp. Absent, the default is `2px at 2x`. A position or size delta of at most `<n>` px is not flagged: `measure` counts it on its `within-tolerance: <count>` line and lists it, with the measured value, in `<changeRoot>/visual-verification/within-tolerance.md`. It never reaches a colour, a missing or extra row, or copy, which flag as before. A value of any other shape is a usage error of `measure` (exit 2). |

The commands table's header folds the same way, to `command|runs` — the same heading
`## workspace isolation` above already establishes for a table of project-declared commands, reused
here rather than invented a second time. **Its `Command` vocabulary is closed** too: a name outside
the eight rows below is reported and its row dropped.

| Command | Required | Meaning |
|---------|----------|---------|
| `setup` | no | Run once before `verify` when the toolchain is missing. |
| `verify` | yes | Runs the checked-in baseline suite. A `<specs>` in it is where `flow.verify` puts the spec paths `specs` printed, space-separated — so the command must run its whole suite when `<specs>` is empty, which happens only when the operator asks for the whole suite, which `flow-guard run-verify-list -full <worktree> visual` runs. A cell with no `<specs>` can only run whole, so `flow-guard run-verify-list` refuses it outside `-full`. Where no selection fills `<specs>`, `--grep @smoke` does: the suite tags its smoke tests `@smoke`. A freshness prefix the row runs before its specs restarts a stale stack itself — on a non-zero `fingerprint` it runs the stop and start commands and continues — rather than fail on it, since every fix round that touches a `ui paths` file stales a stack that does not reload. |
| `capture` | yes | Runs the capture specs the change adds or updates (step 8 of `skills/flow/visual-verify-verifier.md`) and **creates** their new baseline — it is expected to write PNGs that do not yet exist, and that is success, not failure. `verify` above is the regression gate, guarding an already-committed baseline; `capture` is not, and the project's own command must be the variant that succeeds on a first-run write rather than the one built to fail a comparison against nothing. |
| `fingerprint` | no | Exits 0 when the app the stage's probe answered from is serving the worktree's own build, non-zero otherwise. What a bundle's identity is differs per stack, so the project owns the comparison; `flow.verify` owns what a non-zero exit does (one restart from `## run`, then block). Absent means nothing proves the served bundle — a supported state for a project with no served bundle, not a misconfiguration. |
| `start` | no | Starts the stack for this stage's own probe, from the worktree; absent means `## run`. This is where a project moves a port the operator's `## run` keeps fixed. |
| `smoke` | no | A cheap check of the toolchain, run from the capture root by `flow-guard visual-verify-pass prepare` before any verifier row is begun, once per surviving worktree: a non-zero exit is a failing preflight check named `smoke`, so a missing build or a broken harness stops the pass at `STOP: preflight` with no verifier run spent; on success it prints `SMOKE: <worktree> ok in <seconds>s`. For a Playwright project, list the specs without running them. |
| `specs` | no | Prints the specs covering the change's touched ui paths, one per line, run from the regression checkout with `<frontend-root>` and `<merge-base>` substituted — a fix round's re-run substitutes its round base for `<merge-base>` (`skills/flow/fix.md`). Its output reaches `verify` through `verify`'s `<specs>`; an empty output runs the smoke set alone, and a non-zero exit runs it and blocks — neither falls back to the whole suite, which runs only when the operator asks for it, under `flow-guard run-verify-list -full`. Absent means `verify` runs the smoke set alone and `capture` runs as declared. |
| `dev loop` | no | Starts an incremental dev server a fixer looks at its edits on while it iterates (**A fixer iterates on the dev loop**, `skills/flow/fix-visual.md`), against the stack `start` brings up; prose beside the table says where it runs from and how it is stopped. What it serves is never evidence — only the closing `capture` is. Absent means every look the fixer takes is a build through the project's own build commands. |

**Frames at a design-repo tag.** With `design repo` declared, a frame drawn at a tag of that
repository is referenced by the tag and its frame id joined with a slash — cited in a plan as the
`mockups` root, the tag and `<frame id>.png` joined as a path, named so in a sidecar's frame field, its
dark phone's id prefixed `dk-`. `flow-guard render-frames <project root> <file>...` renders each such
reference into the tag's sub-directory of the `mockups` root, a directory that ignores itself and is
never committed, using the `regression checkout`'s Playwright; its header is canonical
for the rendering and its exit codes. A `<tag>` equal to a committed sub-directory of `<mockups>` is
refused. Rendered frames are device renders, so their sidecars carry `frame scale=2 status=26 border=1 bare`.

**The `mockups` sidecar.** A capture spec finds its frames through a `<spec>.mockups` file beside
it — one `<screenshot name> <frame id>` line per pair, `#` comments and blank lines ignored. A
`<screenshot name>` is the name the spec passed to `toHaveScreenshot()`; Playwright's own
`-<platform>` suffix is tolerated on match.

Two comment lines are read by `flow-guard visual-verify-pass measure` (its header is canonical
for what it does with them), each naming a span of a frame's rows by their top in the measured
frame's px (the `a` box `top` its matrix file carries):

- `# departure <frame id> <top>-<bottom> <property>[,<property>…] <cause>` — a departure from
  that frame the change accepts; the cause is what the verifier cites. The properties
  are the flagged keys the departure covers, as the frame line and manifest name them (an over
  row's `gap`, `ink.width`, `box.top`; a band's `gap_above`; `missing` or `extra` for a row that
  status gives). An entry is set aside only when every property it is flagged on is named; one
  flagged on any other property stays flagged whole, so a declaration never covers more than the
  rows and properties it names.
  A line the sidecar on the change's base already carries stands as written. Where `measure`
  cannot resolve the base, or read the sidecar on it, it prints `departure-base: <sidecar> — <why>;
  every # departure line counts as added` and vets every line. A line the change
  adds or edits gives one cause of a closed set:
  - `font` — font rasterisation, over `ink.width` alone, which only a text row carries (**A
    decision attributing a delta to font or text rasterisation**,
    `skills/flow/visual-verify-verifier.md`);
  - `sample-data` — the capture shows other data than the frame's sample;
  - `chrome <component>` — shipped chrome the frame does not draw, naming the component;
  - `not-built <ticket>` — a part another ticket builds, naming that ticket;
  - `frame-contradiction <decision ID>` — frames that contradict each other, naming the drift
    decision that settles the value, an `**ID:**` line of the change's `design.md` (a `design.md`
    `measure` cannot read prints `departure-design: <why>` and refuses every such line) (**A size the frames, or the agents reading them, disagree
    on**, `skills/flow/fix-visual.md`).

  Any other cause, or one carrying `—`, is refused: `measure` prints `departure-refused: <frame id> <span> — <why>` and
  applies none of the line. A measuring misread is no cause: it is a defect of `measure`, fixed
  in the run (**Pipeline defects found mid-run**, `skills/flow-contracts/pipeline.md`).
  With `design repo` declared, an added line applies only once the designer has ruled that exact
  line — its frame, span, properties and cause — `accept` in the design repository's
  `departure-verdicts.txt`, one `<accept|defect|stale> <frame id> <top>-<bottom>
  <property>[,<property>…] <cause>` line per ruling, the departure line's fields after
  `# departure` (**Departure sign-off**, `skills/flow/designer-brief.md`). A changed span,
  property or cause is a new line awaiting its own ruling. Until then `measure` prints
  `departure-unjudged: <ruled fields> — <composite>`, or
  `departure-ruled: <ruled fields> — <defect|stale> — <composite>`, and the rows stay
  flagged; an accepted line prints `departure-accepted: <ruled fields> — <composite>`. A clone
  that is not there, or a `departure-verdicts.txt` it cannot read, prints
  `departure-verdicts: <why>; every added # departure line waits for a verdict`; a clone with no
  such file yet is no rulings.
  A project with no `design repo` row has no sign-off.
  A span covering a row the frame does not flag is wider than the rows it declares and is
  refused: `measure` prints `departure-refused:` for it and applies none of it. A legitimately
  whole-screen departure — a shipped header, antialiasing on every text edge — writes the span
  as the literal `whole`. A multi-row span is refused whole as soon as any row under it is no
  longer flagged, so after a fix moves rows it is re-drafted, never widened. `flow-guard draft-departures <manifest> <cause>...` (its header,
  `stats/internal/guard/visual/draftdepartures.go`, is canonical) drafts one line per flagged
  row top from a `measure` manifest.
- `# owns task-<id> <frame id> <top>-<bottom>` — the rows of that frame plan task `<id>` builds;
  a frame no `owns` line names for a task is the task's whole.

A row `measure` cannot measure — its frame or capture box an empty rect, such as a row laid out
past the bottom of a short box — is listed as `unmeasurable` with the reason `empty rect`, and is
never a pass: it counts toward the flagged total `check-ui-task-measured` refuses, and no sidecar
line sets it aside.

With `mockup frame` declared, the composite `flow.verify` writes is three panels — the
captured frame, the cropped mockup, and a difference panel white wherever any channel differs —
and the stage prints one `<composite path> diff=<ratio>` line per pair, the ratio being the share
of differing pixels. **That ratio is a number the verifier reads beside the panels, never a
threshold**: nothing blocks on it, because an antialiasing difference and a missing control
produce comparable ratios. Without the row the composite is the captured frame on the left and the
mockup on the right, both at native size, and its ratio field carries this literal instead:

```text
diff=n/a
```
`flow-guard compose-mockup-frames`'s own header is canonical for its exit codes, the way this
section already cites its validator, `stats/internal/guard/visual/visualverification.go`, for its shape.

**The full app suite.** One spec, `full-app-suite.spec.ts`, capturing every screen the app has —
the whole-app regression suite, beside the capture specs and reached by `verify` like them.
`flow.verify` updates it on every run and creates it where the checkout has none, then
writes every PNG the suite produced into one archive, `full-app-suite.zip`, directly under the
`screenshots` root, rebuilt from scratch each time. Both names are fixed rather than declared: no
row of the settings table names them, and the spec, its PNGs and the zip are committed wherever
the capture specs are.

**No push to a `regression checkout` is ever automatic** — the change branch's own pushes are **Branch backup** (`skills/flow-contracts/git-boundaries.md`), inside the one repository the run owns. `flow.verify` commits the capture specs and their PNGs to the
`regression checkout` when one is declared and stops there: a commit in the change's worktree of
that checkout goes up with integrate's push under **Branch backup**, and only a commit in its main checkout leaves the handoff
printing the push command for the operator to run by hand. `regression repo` records which repository the checkout is expected to
be, and a mismatch against its real `origin` is reported — but that is an identity assertion, not an
authorisation, because `<project>/.flow/project.md` is tracked and editable in any pull request, and
a file inside a repository cannot authorise a push to another repository.

**Mechanically enforced** by `visual-verify-pass prepare`, which validates the section when visual verify starts (no longer a lint step) with `stats/internal/guard/visual/visualverification.go`, canonical for the
section's exact shape and every violation it reports.
