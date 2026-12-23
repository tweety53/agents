# QA verification

Loaded by `flow.verify` (`skills/flow/verify.md`) post-panel for every worktree whose project declares `## qa` (`flow-guard project-get <wt> qa` exits 0). Runs unconditionally — never skipped by diff paths or `decision.json`.

## Project config

```markdown
## qa

| Setting | Value |
|---------|-------|
| `driver` | `playwright-cli` (DOM web apps) or `playwright-canvas` (canvas apps such as Compose Wasm) |
| `viewport` | `<w>x<h>` (e.g. `390x844`) |
| `helpers` | optional path to Playwright helpers (`fixtures.ts`, `api.ts`) for `playwright-canvas` or account setup |
| `accounts` | optional pointer to seeded test accounts (e.g. `## credentials`) |
```

Stack `start`, `stop`, `fingerprint`, and app URLs are reused from `## visual verification` / `## run`.

## Loop

1. **Ensure stack:** run `flow-guard prepare-workspace --create <worktree>` and export printed vars; probe app URL; if down, start via `## visual verification`'s `start` (else `## run`), and note we started it. Check `fingerprint` if declared so QA never runs against a stale build.
2. **Dispatch:** dispatch one fresh `qa-tester` (`core.md` **Dispatch envelope**, `Role: qa-tester`, `Key: qa-<k>` with `<k>` numeric, starting at 1) reading `skills/flow/qa/agent.md` with:
   - `REPORT FILE: <abs-worktree>/.flow/sdd/qa-report-<k>.md`
   - `ARTIFACTS DIR: <abs-worktree>/.flow/sdd/qa-artifacts/qa-<k>/`
   - Worktree path(s), merge base, app URL(s), `## qa` settings, `<changeRoot>/plan.md` (specifically `### QA checklist`; if absent, derive the checklist from `plan.md`'s `## Summary` and the branch diff against merge base), and on re-runs after a fix, the failing/affected items plus any untested `## Still holds` lines from the latest `pair-judge/fix-<k>.md`.
   - `qa-tester` is read-only on repository source files; it writes only its report, screenshots/logs under `ARTIFACTS DIR`, and temporary driver scripts outside tracked paths (cleaned up before returning).
3. **Evaluate & route:**
   - Append the run's checklist table and findings to `<changeRoot>/qa-verification.md`.
   - **`BLOCKED` or unanswered checklist items:** end `flow.verify` with `-outcome stopped` and stop with `## Question` naming the blocker; never treat an incomplete run as passing.
   - **`Blocker` or `Major` findings:** route to `verify.md`'s **The fix loop** (`Role: fixer`; fix requires a tracked regression case where testable, `skills/flow/lasting-tests.md`), then re-run step 2 scoped to the failed items and any flows the fix diff touched until zero `Blocker`/`Major` findings remain.
   - **`Minor` / `UX Polish` findings alone:** do not open a fix loop; carry them into `<changeRoot>/qa-verification.md` and the handoff summary.
4. **Clean up & stop:** remove any leftover temporary driver scripts outside `.flow/sdd/`, and stop any stack step 1 started (unless `graph check` needs it next).
