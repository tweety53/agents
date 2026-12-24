# Visual verification

The coordinator's loop. Run it when `flow-guard visual-verdict -change <name> <worktree> check` exits 1, unless `decision.json` sets `visual.verify: skipped`.

1. **Start:** run `flow-guard prepare-workspace --create <worktree>`, export what it prints, and ensure the app runs a fresh build (`fingerprint`, when declared).
2. **Capture:** run `visual_verification.capture` (following `visual_verification.notes`) in the worktree or the `regression_checkout` worktree (10-minute timeout). Pair the PNGs with mockup frames by name. A failed or empty capture is a defect.
3. **Verify:** dispatch `Role: visual-verifier`, `Key: visual-verify-<k>` (highest `<k>` + 1) as your skill's **Dispatch** section says, reading `skills/flow/visual-verifier.md`, with `REPORT FILE: <changeRoot>/verify-report-<key>.md`, all change worktrees, the merge base, app URL, change dir, pairs, and the departures the designer ruled `accept`. Every round covers every pair and every item, since only the latest one counts. Split more than 6 pairs by screen group into `Key: visual-verify-<k>-<batch>of<total>`, at most 3 at once.
4. **Act on the reports**, logging each round in `<changeRoot>/visual-verification.md`:
   - **Defects**, and departures without a sign-off below: `skills/flow/verify.md`'s fix loop, then capture and verify again. No round cap.
   - **Blocked or unanswered items:** remove the blocker and run another round. If you cannot: end the stage `-outcome stopped` and stop with `## Question`.
   - **Departure sign-off:** with a `design_repo`, `designer` (`skills/flow/designer-brief.md`) rules departures `accept`, `defect` or `stale` (redrawn at a new tag) and draws undrawn states. Verify again after a ruling; list accepted departures in the handoff.
5. **Finish:** delete task-only captures, commit updated baselines with `--trailer "Flow-Key: flow.visual-verify"`, re-run the `check` until it exits 0, and stop any stack you started.

In `/flow-interactive` the request's executor inspects the frames itself with that checklist and returns the item lines; a blocked item stops the request with `## Question`.
