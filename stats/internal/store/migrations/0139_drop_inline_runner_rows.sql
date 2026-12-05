-- 0139_drop_inline_runner_rows.sql: before `verifier`, run-verify-list
-- recorded its lint and test runs as `runner` dispatches (agent_id inline,
-- keys verify*). They are converted exactly as 0136 converted the inline
-- `verifier` rows: each claims the run-verify-list runs it overlapped -- a
-- worktree of its change in any project, in its window -- by setting their
-- change, or, overlapping none, is copied into guard_runs as one run with an
-- empty worktree (completed or skipped is clear, anything else fired). An
-- open row has no timing to keep. Findings pointing at a row lose the link,
-- and the rows are deleted. A real agent's `runner` row is left as it is.
CREATE TEMP TABLE runner_rows ON COMMIT DROP AS
SELECT d.id, c.project_key, c.name AS change, '-worktrees/' || c.name AS seg, d.started_at, d.ended_at, d.outcome
FROM dispatches d JOIN changes c ON c.id = d.change_id
WHERE d.role = 'runner' AND d.agent_id = 'inline';

CREATE TEMP TABLE runner_matches ON COMMIT DROP AS
SELECT r.id AS runner_id, g.id AS guard_run_id, r.change
FROM runner_rows r JOIN guard_runs g
  ON g.guard = 'run-verify-list' AND g.change IS NULL
 AND (strpos(g.worktree, r.seg || '/') > 0 OR right(g.worktree, length(r.seg)) = r.seg)
 AND g.recorded_at > r.started_at
 AND g.recorded_at - g.duration_ms * interval '1 millisecond' < COALESCE(r.ended_at, r.started_at);

UPDATE guard_runs g SET change = m.change
FROM runner_matches m WHERE g.id = m.guard_run_id;

INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at, change)
SELECT r.project_key, 'run-verify-list', '',
       CASE WHEN r.outcome IN ('completed', 'skipped') THEN 0 ELSE 1 END,
       CASE WHEN r.outcome IN ('completed', 'skipped') THEN 'clear' ELSE 'fired' END,
       GREATEST(0, (extract(epoch FROM r.ended_at - r.started_at) * 1000)::int), r.ended_at, r.change
FROM runner_rows r
WHERE r.ended_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM runner_matches m WHERE m.runner_id = r.id);

UPDATE findings SET dispatch_id = NULL WHERE dispatch_id IN (SELECT id FROM runner_rows);
DELETE FROM dispatches WHERE id IN (SELECT id FROM runner_rows);
