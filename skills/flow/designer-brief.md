# The designer

Loaded by the session that dispatches a `designer` — the parent, when a planner return leaves
`## Undrawn` non-empty and the project declares a design repository (**UI and mockups**,
`skills/flow/plan.md`), or a visual pass's **Departure sign-off** (`skills/flow/visual-verify.md`).
Never by a planner.

**The design repository** is the `design repo` row of `.flow/project.md`'s
`## visual verification` table (`skills/flow-contracts/project-configuration-visual.md`),
`<clone path> <remote>`, read from the change's worktree, never the main checkout; a relative
`<clone path>` resolves against that worktree's root. Before the
dispatch, `git -C <clone> remote get-url origin` must equal `<remote>`; a mismatch is reported and
the items are put to the operator as with no design repository (**UI and mockups**).

**One `designer` dispatch draws every `## Undrawn` item**, in the same turn as the planner return
that left them, unasked. Key `designer-<k>`, `<k>` counting from 1 per change, on the pair the pair
judge picks for it (**Model and effort**, `skills/flow-contracts/model-policy.md`, the prompt saved
as `pair-judge/designer-<k>.md` first), on a `flow-*` agent type, since it writes. Its prompt
carries the two agent-baseline sentences, the report-tersely line, `Role: designer`, the
`## Undrawn` list verbatim, the `<clone> <remote>`, the frames already cited, and on an adjustment
the operator's words verbatim. The designer:

1. works in `<design clone>-worktrees/<change name>` on branch `<change name>` — created from the
   clone's default branch when absent, reused as it stands when present;
2. reads that repository's own instructions first — `CLAUDE.md`, `AGENTS.md`, README, style guide,
   tokens — and follows them exactly, inventing no style they do not state;
3. runs that repository's own stack where its instructions name one, on a port of its own, never a
   server the operator runs; otherwise it serves the worktree with a plain static server, kept
   running until the operator approves;
4. draws each item as frames in that repository's own frame format and on the page its
   instructions say such a frame belongs to, each with the description its sibling frames carry,
   its copy in their voice (the simplest plausible copy where they give none, listed in its report
   — it never asks), and collects every drawn or changed frame on one review page named after the
   change, rendered in full; it renders and reads each frame, fixes what the instructions' own
   checks would flag, and checks every `#<frame id>` anchor resolves;
5. commits, tags the commit `<change name>-designer-<k>` and pushes the branch and the tag —
   `flow-guard render-frames` resolves a frame at a tag only — and reports the review page's URL
   once with a `#<frame id>` anchor per drawn or changed frame (the only URL in the report), each
   frame id and path, the copy it wrote without a rule, the tag and the commit sha.

The parent appends the report to `<sdd>/planner/draft.md`'s `## Answers`; the next planner replaces
each `## Undrawn` item with its frame, cited as `<mockups root>/<tag>/<frame id>.png`.

**The designer review** runs after every return that drew or changed frames, before the
convergence confirm is asked. The parent prints the review page's anchored URLs in full — no other
URL, no PNG, no Artifact copy — then asks through **AskUserQuestion**: **Continue with the
planning** *(recommended)* or the operator's own words on what to change. Words are one more
`designer` dispatch on the same worktree carrying them verbatim, and the review runs again on its
return. **Continue** stops the designer's server and lands the design branch. Under
`## decisions: recommended` the review is not asked and the frames stand.

**Landing the design branch is the approval's own step, unasked.** From the designer's worktree
the parent pushes `HEAD:<default branch>` of the clone as a fast-forward — rebasing onto a fresher
`origin/<default branch>` when refused — then runs `git -C <design clone> pull --ff-only`. The
branch and its tags stay pushed. An unapproved branch is never landed.
