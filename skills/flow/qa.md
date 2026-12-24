# QA verification

Run by `flow.verify` (`skills/flow/verify.md`) after the panel for every worktree whose project declares `qa` (`flow-guard project-get <wt> qa` exits 0), whatever the diff or `decision.json` says. Stack `start`, `stop`, `fingerprint` and app URLs come from `visual_verification` (`start`, `stop`, `fingerprint`), `run`, `stop` and `apps`.

## Loop

1. **Ensure stack:** run `flow-guard prepare-workspace --create <worktree>` and export the printed vars; probe the app URL; if down, start it and note that we did. Check `fingerprint` if declared, so QA never runs against a stale build.
2. **Dispatch** one fresh `qa-tester` (your skill's **Dispatch** section, `Role: qa-tester`, `Key: qa-<k>`, `<k>` one past the highest in the change) reading `skills/flow/qa/agent.md`, with:
   - `REPORT FILE: <changeRoot>/qa-report-<k>.md`
   - `ARTIFACTS DIR: <changeRoot>/qa-artifacts/qa-<k>/`
   - worktree path(s), merge base, app URL(s), the `qa` settings and `<changeRoot>/plan.md` (`### QA checklist`; if absent, derive it from the rest of `plan.md` and the branch diff);
   - on a re-run, the failed items, the flows the fix diff touched and any untested `## Still holds` lines from the latest `<changeRoot>/pair-judge/fix-<k>.md`.

   It writes only its report, artifacts and temporary driver scripts outside tracked paths.
3. **Route:** append the checklist table and findings to `<changeRoot>/qa-verification.md`.
   - **`BLOCKED` or unanswered items:** end `flow.verify` with `-outcome stopped` and stop with `## Question` naming the blocker; an incomplete run never passes.
   - **`Blocker` or `Major`:** `verify.md` **The fix loop** (`Role: fixer`, with a tracked regression test where testable), then step 2 again, until none remain.
   - **`Minor` / `UX Polish` alone:** no fix loop; carry them into the handoff.
4. **Clean up:** remove leftover driver scripts outside `<changeRoot>` and stop a stack step 1 started (unless `graph check` needs it next).
