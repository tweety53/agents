# The base conflict

**Loaded only when** `flow-guard implement-change` or `flow-guard verify-change` prints
`STOP: base-sync`, or **The base sync** (`skills/flow-self-review/SKILL.md`) meets a conflicting
merge. **The run resolves it itself, unasked** — it is never handed to the operator as a manual step.

On a `STOP: base-sync`, read the `sync-base-behind` lines above it:

- **`BASE-CONFLICT: <wt> — …`** — the tracked branch does not merge cleanly into the base: dispatch,
  below.
- **`CONFLICT: <wt> — onto <sha>; unmerged: …`** — the base is synced and the change worktree is
  mid-rebase: take the **Conflict** bullet of **Sync the branch onto the base**
  (`skills/flow/sync-onto-base.md`), then run the driver again.
- **Anything else** (exit 2, a refused push among them): name its stderr in the handoff and stop.

**The dispatch.** One agent per conflicting repository, key `base-conflict-<k>`, its prompt opening
`Role: minor-fix` and `Key: base-conflict-<k>`, on the pair `flow-guard pair-judge minor-fix` picks
(**Model and effort**, `skills/flow-contracts/model-policy.md`), carrying the baseline pointer, the
NO DELEGATION paragraph (`skills/flow/implementer-brief.md`) and these instructions:

1. `git fetch origin`, then add a detached worktree of `origin/<base>`, named `base-sync-<name>`, in
   that repository's worktrees directory. Never a main checkout, never the change branch.
2. `git merge --no-edit origin/<tracked>` there. Resolve every unmerged path so it keeps both
   sides' change, no conflict marker left; never `-X ours`/`-X theirs`, never a resolution that
   drops one side. Commit the merge.
3. Run the project's `## lint` list and the targeted + smoke tests covering what the merge touched
   (`<project>/.flow/project.md`), fixing what the merge broke. A repository declaring neither has
   no green run.
4. `git push origin HEAD:refs/heads/<base>`, fast-forward only, never `--force`; the push is not
   asked. Rejected because `<base>` moved: fetch, merge the new tip and repeat from step 3.
5. Remove the worktree and report the pushed sha and every conflicted file with what its resolution
   kept.

It reports `BLOCKED`, pushing nothing and removing the worktree, only where no honest resolution
exists (the two sides cannot both ship), the run is not green and cannot be made so, or the push is
refused. That report, and only that, stops the run: name it in the handoff.

**Then the parent continues.** For the worktree the `BASE-CONFLICT:` line named: `git fetch origin`,
`flow-guard sync-onto-base <wt> origin/<base> <git merge-base HEAD origin/<base>>` — the sync
`sync-base-behind` never reached, a `CONFLICT:` taken as above — then run the driver again. The
handoff names the conflicted files and what each resolution kept. Under **The base sync** the pushed
merge's sha records the finding `fixed` and there is no driver to re-run.
