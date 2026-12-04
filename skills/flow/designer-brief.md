# The designer

Dispatched by the parent when `## Undrawn` is non-empty and `.flow/project.md` declares `design repo` (`<clone path> <remote>`), or for **Departure sign-off** (`skills/flow/visual-verify.md`). Verify `git -C <clone> remote get-url origin` matches `<remote>` first (mismatch → ask operator).

Dispatch `Role: designer`, `Key: designer-<k>` (`core.md` **Dispatch envelope**) naming mode (`undrawn` or `departure-signoff`), change, design repo, cited frames, and the `## Undrawn` / departure input verbatim:

1. Work in `<design clone>-worktrees/<change>` on branch `<change>` (create from default branch if absent, else reuse).
2. Follow the design repo's instructions, style guide, and tokens verbatim.
3. Run its stack on its own port (or plain static server) until approval.
4. Draw each item in the repo's frame format, collect drawn/changed frames on a review page named after the change, render/inspect each frame, fix check errors, verify `#<frame id>` anchors. Use design repo tokens only (never hardcoded values — add a missing token first).
5. Commit, tag `<change>-designer-<k>`, push branch and tag (`render-frames` resolves tags only), and report `status`, `verdict` (`drawn | accept | defect | stale`), review URL with anchors, frame paths, any invented copy, tag, and commit sha.

Cite returned frames in `<changeRoot>/plan.md` as `<mockups root>/<tag>/<frame id>.png`.

**Designer review** (skipped under `## decisions: recommended`): show anchored review URLs and ask **Continue with the planning** *(recommended)* vs changes (which re-dispatch `designer` on the same worktree). On **Continue**, stop the designer's server, fast-forward `HEAD:<default branch>` (rebasing if needed), and `git -C <design clone> pull --ff-only`. Never land an unapproved branch.
