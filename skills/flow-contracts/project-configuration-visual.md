# Project configuration — visual verification

The `## visual verification` section of **Project configuration** (`skills/flow-contracts/core.md`),
read by `flow-guard check-visual-trigger` and `flow-guard render-frames`, and by the visual-verify loop (`skills/flow/visual-verify.md`), which runs `capture`.

## visual verification

One settings table (`| Setting | Value |`), then one commands table (`| Command | Runs |`), declared
once; prose beside them is not read. Both vocabularies are closed.

| Setting | Required | Meaning |
|---------|----------|---------|
| `ui paths` | yes | Comma-separated globs relative to each `## apps` root; a diff matching none skips the visual part of `flow.verify`. |
| `screenshots` | yes | The root `verify` and `capture` write PNGs under, searched recursively — relative to the regression checkout when declared, else the project root. |
| `regression checkout` | no | Absolute path of the repository capture specs and PNGs are committed to (absent: the change's own branch); resolves to that repository's change worktree when one exists (**Roots in `## apps` are main checkouts**, `core.md`). |
| `regression repo` | with `regression checkout` | The URL that checkout's `origin` must equal — an identity assertion, never an authorisation to push. |
| `mockups` | no | Directory of `<frame id>.png` files, searched recursively; pairs each capture with its frame in the visual-verify loop. A screenshot pairs with the frame whose stem is the screenshot's file stem less a trailing `-darwin`, `-linux` or `-win32`, else less one further `-<project>` segment — Playwright's `<name>-<project>-<platform>.png` pairs with `<name>.png`, so a capture spec names its screenshot after the frame id. Of frames sharing a stem across tag directories the most recently written wins. |
| `design repo` | no | `<clone path> <remote>`: the design repository `flow-guard render-frames` renders tagged frames from; `origin` must equal `<remote>`. |

| Command | Required | Meaning |
|---------|----------|---------|
| `setup` | no | Run once before `verify` when the toolchain is missing. |
| `verify` | yes | Runs the baseline suite; `<specs>` receives the `specs` output, `--grep @smoke` the smoke set when nothing is selected. The whole suite runs only under `flow-guard run-verify-list -full <worktree> visual`, on the operator's ask. A freshness prefix restarts a stale stack rather than failing. |
| `capture` | yes | Runs the change's capture specs and **creates** their baseline — a first-run write is success. |
| `fingerprint` | no | Exits 0 when the probed app serves the worktree's own build; non-zero gets one restart, then blocks. |
| `start` | no | Starts the stack for the stage's probe (absent: `## run`). |
| `smoke` | no | A cheap toolchain check before visual verification runs. |
| `specs` | no | Prints the specs covering the touched ui paths (`<frontend-root>`, `<merge-base>` substituted); empty or failing runs the smoke set, never the whole suite. |
| `dev loop` | no | An incremental dev server a fixer looks at while iterating — never evidence; only the closing `capture` is. |

**Frames at a design-repo tag** are cited as `<mockups>/<tag>/<frame id>.png` (dark variant `dk-`),
rendered by `flow-guard render-frames <project root> <file>...` into a self-ignoring directory.

**No push to a `regression checkout` is ever automatic.** A capture commit in the change's worktree
of it goes up with integrate's push (**Branch backup**, `workspace.md`); one in its main
checkout leaves the push command in the handoff for the operator.
