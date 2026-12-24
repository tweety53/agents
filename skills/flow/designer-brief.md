# The designer

For `## Undrawn` items in a project declaring `visual_verification.design_repo` (`path`, the clone, relative to the project root unless absolute; `remote`), and for **Departure sign-off** (`skills/flow/visual-verify.md`). Parent: check the clone's `origin` matches `remote` (mismatch: ask), then dispatch `Role: designer`, `Key: designer-<k>` (your skill's **Dispatch** section) with mode (`undrawn` | `departure-signoff`), change, design repo, cited frames and the input verbatim. Past ~5 frames, run sequential rounds by screen group.

## Designer

1. Work in `<design clone>-worktrees/<change>`, branch `<change>`.
2. Follow the repo's instructions, style guide and tokens; add a missing token before using a value. Run its stack on its own port until approval.
3. Draw each item in the repo's frame format; render and inspect each frame.
4. Give one URL showing before and after of every changed frame: the repo's own diff view, else a before/after page you build. `<ref>` is the default branch in round 1, then the previous round's tag. Open it and check every frame.
5. Commit, tag `<change>-designer-<k>`, push branch and tag, and report `status`, `verdict` (`drawn | accept | defect | stale`), diff URL, frame paths, invented copy, tag, commit sha.

## Parent

- **Planning:** show the latest round's diff URL and ask **Continue with the planning** *(recommended)* or changes (re-dispatch). On Continue, push `HEAD:<default branch>` fast-forward (rebase if needed), `git -C <design clone> pull --ff-only`, stop the server. Never land an unapproved branch.
- **After planning:** never stop to ask about designs; run on the tags, branch unlanded. The handoff gives one diff URL for every frame changed since planning began (`<ref>` = parent of the first design commit), server up and URL curled. On approval, land as above before the change lands. `integrate-change cleanup` stops leftover servers.
