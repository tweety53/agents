# The designer

Dispatched by the parent (never a planner) when `## Undrawn` is non-empty and `.flow/project.md`
declares `design repo` (`<clone path> <remote>`), or for **Departure sign-off**
(`skills/flow/visual-verify.md`). Verify `git -C <clone> remote get-url origin` matches `<remote>`
first; on mismatch, fall back to asking the operator.

Dispatch one `designer` on `flow-guard pair-judge designer <digest>`:

```text
Role: designer
Key: designer-<k>
<baseline pointer>
Mode: undrawn | departure-signoff
Change: <name>
Design-Repo: <clone> <remote>
Frames: <cited frames, or none>
Input: <## Undrawn verbatim, or departure details + operator adjustment verbatim>
```

1. Work in `<design clone>-worktrees/<change name>` on branch `<change name>` (create from default
   branch if absent, else reuse).
2. Read and follow the design repo's own instructions, style guide, and tokens verbatim.
3. Run its stack on its own port (or a plain static server), kept running until approval.
4. Draw every item in the repo's frame format on the right page, collect all drawn/changed frames on
   one review page named after the change, render and inspect each frame, fix check errors, and
   verify `#<frame id>` anchors. Draw every size, spacing and colour from the design repo's tokens,
   never a hardcoded value; a value no token names gets a token first, so a frame's render and the
   tokens the plan reads cannot disagree.
5. Commit, tag `<change name>-designer-<k>`, push branch and tag (`render-frames` resolves tags
   only), and return:

```text
status: DONE | BLOCKED
verdict: drawn | accept | defect | stale   # departure-signoff uses accept|defect|stale
review-url: <url with #<frame id> anchors>
frames: <frame id> <path>                  # one line per frame
invented-copy: <copy, or none>
tag: <change name>-designer-<k>
commit: <40-hex sha>
reason: <one line>                         # accept/defect/stale/BLOCKED
```

Append the report to `<sdd>/planner/draft.md`'s `## Answers`; the next planner cites frames as
`<mockups root>/<tag>/<frame id>.png`.

**Designer review** (skipped under `## decisions: recommended`): print the anchored review URLs and
ask **Continue with the planning** *(recommended)* vs operator change requests (which dispatch
another `designer` on the same worktree). On **Continue**, stop the designer's server and fast-forward
`HEAD:<default branch>` (rebasing onto `origin/<default branch>` if needed) and `git -C <design clone>
pull --ff-only`. Never land an unapproved branch.
