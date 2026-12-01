# Live check

Loaded during `flow.verify` by the load directive of **Live check**
(`skills/flow/verify-and-handoff.md`), only when `design.md` carries a `### Live check` (under `## Verification`)
naming something to exercise. Every section name below without a path is a section of
`skills/flow/verify-and-handoff.md`.

Once both groups of the lint and test list have exited —
never while either still runs — with the parent's own Bash calls: when the stack's worktree-resolved URLs do not answer, start it as **One stack for the verification tasks**
(`skills/flow/implement.md`) does; then exercise what the section names — a proxy (an earlier capture, a neighbouring check) never stands for an item the section names unless that item is infeasible in this environment, and an unexercised item is exercised before the stage ends — and write each
before/after figure, beside the failure look the section states, to `live-verification.md` in
the change's directory (**A change's directory**, `skills/flow-contracts/core.md`), a
gitignored planning path written on disk and nothing else. **Before the check starts, every
earlier `HEAD:` line is removed from the record; only once every item the section names matched
are the record's last lines one column-0 `HEAD: <sha>` per worktree of the resolved set, its
`git -C <worktree> rev-parse HEAD`** — a failure look, a stack that will not start or an
interrupted check writes none. `flow-guard check-unfinished-work` holds the change open while a
worktree carries a code commit after every recorded sha — a commit touching only the change's
directory, or a capture or reshape commit, never counts, while a rebase onto a moved base makes
the record stale — so a re-verify after new code runs this check again. **A before figure is measured from a
detached worktree at the merge base** — `git -C <worktree> worktree add --detach
<project>-worktrees/<name>-before <merge-base>` (`<project>` absolute, **Git boundaries**,
`skills/flow-contracts/git-boundaries.md`), the base's stack run from there, then stopped, and the worktree
removed with `git worktree remove` once the figure is written — never by checking base sources out
over the change worktree. A before figure already in
`<abs-worktree>/.superpowers/sdd/live-before.md`, measured while pass 1's panel read
(`skills/flow/review-panel.md`), is copied into the record only when the merge-base sha it records equals the current `git -C <abs-worktree> merge-base` — a round-boundary rebase moves the base (`skills/flow/review-panel-fix-round.md`) — and is measured again otherwise. The `## Report` gains one line, `live check — <matched | failure look>`. A figure that
shows the failure look is the branch's own defect and takes the fix procedure
(`skills/flow/fix.md`); a stack that will not start ends the turn as a failed
command's environment cause does. **A step of the check the operator waives runs on its cheapest safe proxy instead** — a scratch
database, a throwaway container — never simply dropped, and the `## Report` line names the proxy. The verifier row's `end` (**Recording.**, above) is recorded
after this check, not before it: `-outcome blocked -cause test-failure` on a failure look,
`-cause environment` on a stack that will not start. The stack stays up for **Visual
verification**.

**The check runs at the smallest footprint that proves its claim** — the lowest parallelism, the
fewest inputs that still prove the claim — and widens only once that run
passes.

**A check command that outlasts the Bash tool's foreground limit runs with the tool's
`run_in_background`**, its log and exit status written under the change's directory (**A
change's directory**, `skills/flow-contracts/core.md`) rather than a fixed `/tmp` path, and
the parent waits on the tool's completion notice — never a hand-built `nohup` and a polling loop.
