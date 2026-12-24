# Land, self-review and clean up

Run `flow-guard integrate-change` from outside every worktree. It ends on `NEXT:` or on `STOP: <kind> — <what to do>`: do what the line says and re-run once. If the cause is not yours (a dirty main checkout, no remote), report it and ask. Exit 2 stops.

## Prepare

Delete task-only captures and commit that, then:

```bash
flow-guard integrate-change prepare <main-checkout> <name>
```

`NEXT:` naming `cleanup` skips to **Clean up**. For `unfinished-work`, finish or withdraw each named item and list what you did under 🤖.

## Commit and land

```bash
flow-guard integrate-change commit <main-checkout> <name> <worktree>="<type>(<module>): <subject>"...
flow-guard integrate-change land <main-checkout> <name> --route "<route>"
```

Give one subject per worktree `NEXT:` names.

`<route>` is the one the operator named in this session. If they named none, run `land` without `--route`, which stops the stage, then end the run with the open question "How should this land?": no options, no default, no recommendation. Pass the answer as `--route`. If `land` stops on an unknown route, map the operator's words to a value it accepts; if they fit none, ask the same question again without listing the values.

When `gh` is unusable, print the create-PR URL, ask whether it was opened, and re-run with `--pr-url <worktree>=<url|none>`.

## Conflict

Resolve in place, keeping what both upstream and this change intend, then `git add` and `git -C <worktree> rebase --continue`. Never `rebase --abort`, `--skip`, or `-X ours`/`-X theirs`.

- A file this change replaced and upstream modified: carry the upstream change into the replacement and keep the file deleted.
- A visual baseline PNG: recapture it on the rebased worktree, and stop any stack you started.
- Any other modify/delete or binary conflict, or upstream removed code this change needs: leave the rebase in place and ask.

Then run lint and test once in each rebased worktree; a failure stops before landing.

```bash
vars=$(flow-guard prepare-workspace <worktree>) && env $(printf '%s' "$vars") flow-guard run-verify-list <worktree> lint,test <name>
```

Name the resolutions in the handoff.

## Self-review pass

After landing and before cleanup, unless `flow.self-review` is already completed: run `skills/flow/self-review.md` in the canonical worktree, then, unless it went to a fix run, `flow stage end -command '/flow' -stage flow.self-review -outcome completed <name>`.

**Merge and push** goes on to **Clean up**. The other routes stop with a brief handoff: change, route, PR URL, next step, `/flow <name>`.

## Clean up

```bash
flow-guard integrate-change cleanup <main-checkout> <name>
```

Give it a 10-minute timeout (`timeout: 600000`), since it runs the project's `post_land` command. If it refuses a worktree for work that has not landed, go back to **Prepare**.

On `JIRA: transition <KEY> to Done`, do it; a failure is `⚠ Jira: skipped — <reason>`. Report the final state of the change, worktrees, remote branch, main checkout and Jira, with any `REFRESH-REFUSED` or `POST-LAND-FAILED` line verbatim, and no next command.
