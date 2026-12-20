# The designer

Dispatched by the parent when `## Undrawn` is non-empty and `.flow/project.md` declares `design repo` (`<clone path> <remote>`), or for **Departure sign-off** (`skills/flow/visual-verify.md`). Verify `git -C <clone> remote get-url origin` matches `<remote>` first (mismatch → ask operator).

Dispatch `Role: designer`, `Key: designer-<k>` (`core.md` **Dispatch envelope**) naming mode (`undrawn` or `departure-signoff`), change, design repo, cited frames, and the `## Undrawn` / departure input verbatim. When the input spans more than ~5 frames across independent flows or screens, split into sequential rounds by flow/screen group (one `designer` at a time on the shared design worktree) so each dispatch stays bounded:

1. Work in `<design clone>-worktrees/<change>` on branch `<change>` (create from default branch if absent, else reuse).
2. Follow the design repo's instructions, style guide, and tokens verbatim.
3. Run its stack on its own port (or plain static server) until approval.
4. Draw each item in the repo's frame format, render/inspect each frame, fix check errors. Use design repo tokens only (never hardcoded values — add a missing token first).
   **The review is a diff.** The operator sees every drawn or changed frame's before and after on one URL, without searching or clicking. Use the design repo's own diff view when it has one (gymie-design: `index.html?diff=<ref>` on its `serve` command), with `<ref>` = the default branch in round 1 and the previous round's tag (`<change>-designer-<k-1>`) after. A repo without one gets a page that draws each frame's before and after side by side (if that needs viewer code, add it to the design repo). Never report a list of links, a flow page or `#<frame id>` anchors as the review. Open the URL yourself and confirm every changed frame shows with its before and after.
5. Commit, tag `<change>-designer-<k>`, push branch and tag (frame rendering resolves tags only), and report `status`, `verdict` (`drawn | accept | defect | stale`), the diff URL, frame paths, any invented copy, tag, and commit sha.

**Designer review** (planning): show the latest round's one diff URL (never earlier rounds' URLs or per-frame links) and ask **Continue with the planning** *(recommended)* vs changes (which re-dispatch `designer` on the same worktree). On **Continue**, fast-forward `HEAD:<default branch>` (rebasing if needed), `git -C <design clone> pull --ff-only`, then stop the designer's server. Never land an unapproved branch.

**After planning** (implement, verify, departure sign-off, fixes): never stop or ask mid-run about designs. Keep the run going on the designer's tags and leave the branch unlanded. The handoff shows one diff URL for the whole change's designs, every frame drawn or changed since planning began (`<ref>` = the parent of the change's first design commit, whether or not it has landed), with the server up and the URL curled. Approval there lands the branch and stops the server as above, before the change itself lands; `integrate-change cleanup` stops any server still running from the design worktree.
