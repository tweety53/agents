# Project configuration — visual verification

The `## visual verification` section of **Project configuration** (`skills/flow-contracts/core.md`).
Its exact shape and every violation are `stats/internal/guard/visual/visualverification.go`'s,
checked by `flow-guard visual-verify-pass prepare` when visual verify starts.

## visual verification

One settings table (`| Setting | Value |`), then one commands table (`| Command | Runs |`), declared
once; prose beside them is not read. Both vocabularies are closed.

| Setting | Required | Meaning |
|---------|----------|---------|
| `ui paths` | yes | Comma-separated globs relative to each `## apps` root; a diff matching none skips the visual part of `flow.verify`. |
| `screenshots` | yes | The root `verify` and `capture` write PNGs under, searched recursively — relative to the regression checkout when declared, else the project root. |
| `regression checkout` | no | Absolute path of the repository capture specs and PNGs are committed to (absent: the change's own branch); resolves to that repository's change worktree when one exists (**Roots in `## apps` are main checkouts**, `core.md`). |
| `regression repo` | with `regression checkout` | The URL that checkout's `origin` must equal — an identity assertion, never an authorisation to push. |
| `mockups` | no | Directory of `<frame id>.png` files; enables composing captures against frames. |
| `mockup frame` | no | `scale=<int> status=<px> border=<px> [bare]` — crops each frame to its content and size-checks captures; a sidecar's `frame <geometry>` / `frame none` line overrides it. |
| `design repo` | no | `<clone path> <remote>`: the design repository `flow-guard render-frames` renders tagged frames from; `origin` must equal `<remote>`. |
| `preflight apps` | no | `<app-root>=<url>` cells `visual-verify-pass prepare` probes when no `--app` is given. |
| `tolerance` | no | `<n>px at <k>x` (default `2px at 2x`): deltas within it are listed, not flagged; never applied to colour, missing/extra rows or copy. |

| Command | Required | Meaning |
|---------|----------|---------|
| `setup` | no | Run once before `verify` when the toolchain is missing. |
| `verify` | yes | Runs the baseline suite; `<specs>` receives the `specs` output, `--grep @smoke` the smoke set when nothing is selected. The whole suite runs only under `flow-guard run-verify-list -full <worktree> visual`, on the operator's ask. A freshness prefix restarts a stale stack rather than failing. |
| `capture` | yes | Runs the change's capture specs and **creates** their baseline — a first-run write is success. |
| `fingerprint` | no | Exits 0 when the probed app serves the worktree's own build; non-zero gets one restart, then blocks. |
| `start` | no | Starts the stack for the stage's probe (absent: `## run`). |
| `smoke` | no | A cheap toolchain check before any verifier runs; non-zero is `STOP: preflight`. |
| `specs` | no | Prints the specs covering the touched ui paths (`<frontend-root>`, `<merge-base>` substituted); empty or failing runs the smoke set, never the whole suite. |
| `dev loop` | no | An incremental dev server a fixer looks at while iterating — never evidence; only the closing `capture` is. |

**Frames at a design-repo tag** are cited as `<mockups>/<tag>/<frame id>.png` (dark variant `dk-`),
rendered by `flow-guard render-frames <project root> <file>...` into a self-ignoring directory; their
sidecars carry `frame scale=2 status=26 border=1 bare`.

**The `mockups` sidecar.** `<spec>.mockups` beside a capture spec: one `<screenshot name> <frame id>`
line per pair. Two comment lines are read by `flow-guard visual-verify-pass measure` (canonical for
their handling):

- `# departure <frame id> <top>-<bottom>|whole <property>[,…] <cause>` — an accepted departure,
  covering only the rows and properties it names. A line the change adds needs a cause of the closed
  set `font` (`ink.width` only), `sample-data`, `chrome <component>`, `not-built <ticket>`,
  `frame-contradiction <decision ID>`; with `design repo` declared it applies only once the designer
  ruled it `accept` in `departure-verdicts.txt` (**Departure sign-off**,
  `skills/flow/visual-verify.md`). A refused line applies nothing; a span is re-drafted after a fix,
  never widened (`flow-guard draft-departures <manifest> <cause>...` drafts lines). A measuring misread
  is a `measure` defect: report `BLOCKED`.
- `# owns task-<id> <frame id> <top>-<bottom>` — the rows a plan task builds; none means the whole
  frame.

An `unmeasurable` row is never a pass. Each composite's `diff=<ratio>` (or `diff=n/a` without
`mockup frame`) is read beside the panels, never a threshold.

**The full app suite** — `full-app-suite.spec.ts` capturing every screen, updated (or created) by
every `flow.verify`, its PNGs zipped into `full-app-suite.zip` under the `screenshots` root, all
committed where the capture specs are.

**No push to a `regression checkout` is ever automatic.** A capture commit in the change's worktree
of it goes up with integrate's push (**Branch backup**, `git-boundaries.md`); one in its main
checkout leaves the push command in the handoff for the operator.
