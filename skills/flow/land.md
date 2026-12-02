# Land, self-review and cleanup

Loaded on a bare `/flow` at `IN_PROGRESS` or from **Write `IN_PROGRESS`** (`skills/flow/verify.md`).

`flow-guard integrate-change` runs every mechanical step from the parent's shell outside every
worktree (pass `--harness` and `--session-token` when given), ending on `NEXT:` (exit 0) or
`STOP: <kind>` (exit 1). On a `STOP`, fix the cause and re-run once; if not yours (dirty main
checkout, base mismatch, no remote, missing `gh`), report its lines and ask the operator. Exit 2
stops.

## Deciding which run this is

Whether the branch has reached its base decides. Delete task-only captures (`skills/flow/visual-verify.md`)
and commit on the change branch first, then:

```bash
flow-guard integrate-change prepare <main-checkout> <name>
```

`NEXT:` naming `cleanup` goes to **Run 2**. `STOP` handling:
- `unfinished-work` — **Finish it — never a prompt** (`skills/flow/verify.md`), re-run `prepare`.
- `sync-conflict` — **Conflict**, re-run `prepare`.
- `base-mismatch` — move worktree `<wt>` onto `<b>`: `git -C <wt> config branch.spectre/<name>.flowBase <b>`,
  `git -C <wt> rebase --onto origin/<b> <recorded merge base>`,
  `flow state add-worktree -C <canonical-worktree> <name> <wt> $(git -C <wt> merge-base HEAD origin/<b>)`,
  then re-run `prepare`.
- `no-remote` — report that the repo has no remote.

**The route.** `ROUTE: <route>` is the project's `## default landing route`: take it unasked and
note it in the handoff. Only `ROUTE: ask` asks (reporting any existing PR first): **Open a pull
request** *(default, recommended)*, **Merge and push**, or **Handle it manually**.

## Run 1 — commit and land

```bash
flow-guard integrate-change commit <main-checkout> <name> <worktree>="<type>(<module>): <what the implementation does>"...
flow-guard integrate-change land <main-checkout> <name> [--route "<route>"]
```

One subject per worktree `NEXT:` names, from `prepare`'s diffstat. On `STOP`: `sync-conflict` →
**Conflict**, re-run `land`; `landing-route` → ask route, re-run with `--route`; `pr` (no usable `gh`) →
print forge create-PR URL, ask if opened, re-run `land` with `--pr-url <worktree>=<url|none>`.

## Conflict

Resolve in place: read both sides, keep upstream *and* this change's intent, no markers left,
`git add`, `git -C <worktree> rebase --continue`. Never `rebase --abort`, `--skip`, or
`-X ours`/`-X theirs`.

- Modify/delete on a file this change replaced: carry upstream intent into the replacement, keep
  deleted, note in handoff.
- Stop and ask only when no honest resolution exists (other modify/delete, non-baseline binary,
  upstream removed something needed): leave rebase as-is, report files and why.
- Conflicted visual-baseline PNG: recapture (`capture --update-snapshots=all` against synced app
  worktrees), `git add`, stop any stack you started, continue. Restore a screen file whose hand
  resolution already cost a visual fix round (`git checkout <pre-rebase sha> -- <path>`) and
  re-apply base behaviour.
- After resolving: run `## lint` and `## test` once (failure stops before landing); recapture any
  recorded baseline; name conflicted files and resolutions in handoff.

## Run the self-review pass

After `land`, in the canonical worktree, before cleanup (skipped if `flow.self-review` is already
completed): write `flow self-review bundle -C <canonical-worktree> -change <name>` to
`<sr-dir>/bundle.md`, run steps 2–4 of `skills/flow-self-review/SKILL.md`, and end:

```bash
flow stage end -command '/flow' -stage flow.self-review -outcome completed <name>
```

If the pass finds a product defect, end `-outcome stopped` at step 2 and enter a fix run for that
defect (beginning `flow.self-review` again before the next pass).

**Merge and push** continues into **Run 2**; **pull request** and **manual** stop and print:

````
## Branch integrated — waiting on the merge | merged and waiting on run 2

**Change:** <name>
**Route:** pull request | merged and pushed | manual
**PR:** <prUrl> | none — merged directly | none — you are handling it

<what the operator must do before the next run>

Next:
/clear
```
/flow <name>
```
````

## Run 2 — cleanup

```bash
flow-guard integrate-change cleanup <main-checkout> <name>
```

Run with Bash `timeout: 600000` (can restart `flowd`). `STOP` handling: `self-review-report` → run
the pass above and re-run; `change-save` → restore named file and re-run; `worktree-cleanup`
`REFUSED: … check 3` → Run 1 again.

Transition the Jira issue to Done on `JIRA: transition <KEY> to Done` (after the state write; a
failure is `⚠ Jira: skipped — <reason>`). Finish every post-landing item (self-review `fixed` rows,
Jira transitions) before printing the handoff:

```
## Finished

**Change:** <name>
**Worktrees:** removed | left alone — <reason>
**Remote branch:** deleted | already gone | not deleted — <reason>
**Main checkout:** fast-forwarded | already current | <REFRESH-REFUSED line>
**Jira:** <KEY> → Done | none linked | ⚠ Jira: skipped — <reason>
```

Include `REFRESH-REFUSED` or `FLOWD-RESTART-FAILED` (with its `make` command) verbatim. No next
command on a completed run 2.
