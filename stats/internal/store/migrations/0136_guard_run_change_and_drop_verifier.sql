-- 0136_guard_run_change_and_drop_verifier.sql: lint and test runs are no
-- agent dispatches. flow-guard run-verify-list stops recording a `verifier`
-- dispatch row and names its change on its own guard run instead
-- (guard_runs.change); run timings read lint and test time from those runs.
--
-- Each inline `verifier` row (run-verify-list's own) either claims the
-- run-verify-list runs it overlapped -- a worktree of its change in any
-- project (a peer repository's runs key to that repository), in its window
-- -- by setting their change, or, overlapping none, is copied into
-- guard_runs as one run, so history keeps its timing once: completed or
-- skipped is clear, anything else fired. An open row has no timing to keep.
-- Findings pointing at a row lose the link, and the rows are deleted.
--
-- A non-inline `verifier` row was a real agent: a live UI check becomes
-- visual-verifier, any other becomes explorer. dispatch_class stops folding
-- runner and visual-verifier into `verifier`: each is its own class.
ALTER TABLE guard_runs ADD COLUMN IF NOT EXISTS change text;
ALTER TABLE archive_guard_runs ADD COLUMN IF NOT EXISTS change text;
CREATE INDEX IF NOT EXISTS guard_runs_change ON guard_runs (project_key, change) WHERE change IS NOT NULL;

CREATE TEMP TABLE verifier_rows ON COMMIT DROP AS
SELECT d.id, c.project_key, c.name AS change, '-worktrees/' || c.name AS seg, d.started_at, d.ended_at, d.outcome
FROM dispatches d JOIN changes c ON c.id = d.change_id
WHERE d.role = 'verifier' AND d.agent_id = 'inline';

CREATE TEMP TABLE verifier_matches ON COMMIT DROP AS
SELECT v.id AS verifier_id, g.id AS guard_run_id, v.change
FROM verifier_rows v JOIN guard_runs g
  ON g.guard = 'run-verify-list' AND g.change IS NULL
 AND (strpos(g.worktree, v.seg || '/') > 0 OR right(g.worktree, length(v.seg)) = v.seg)
 AND g.recorded_at > v.started_at
 AND g.recorded_at - g.duration_ms * interval '1 millisecond' < COALESCE(v.ended_at, v.started_at);

UPDATE guard_runs g SET change = m.change
FROM verifier_matches m WHERE g.id = m.guard_run_id;

INSERT INTO guard_runs (project_key, guard, worktree, exit_code, outcome, duration_ms, recorded_at, change)
SELECT v.project_key, 'run-verify-list', '',
       CASE WHEN v.outcome IN ('completed', 'skipped') THEN 0 ELSE 1 END,
       CASE WHEN v.outcome IN ('completed', 'skipped') THEN 'clear' ELSE 'fired' END,
       GREATEST(0, (extract(epoch FROM v.ended_at - v.started_at) * 1000)::int), v.ended_at, v.change
FROM verifier_rows v
WHERE v.ended_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM verifier_matches m WHERE m.verifier_id = v.id);

UPDATE findings SET dispatch_id = NULL WHERE dispatch_id IN (SELECT id FROM verifier_rows);
DELETE FROM dispatches WHERE id IN (SELECT id FROM verifier_rows);

UPDATE dispatches SET role = CASE WHEN dispatch_key LIKE '%live-check%' THEN 'visual-verifier' ELSE 'explorer' END
WHERE role = 'verifier';

CREATE OR REPLACE FUNCTION dispatch_class(role text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT CASE role
    WHEN 'panel-reviewer' THEN 'reviewer' WHEN 'panel-rerun' THEN 'reviewer'
    WHEN 'gated-reviewer' THEN 'reviewer' WHEN 'gated-re-reviewer' THEN 'reviewer'
    WHEN 'self-review-pass' THEN 'reviewer' WHEN 'loop-review-1' THEN 'reviewer'
    WHEN 'loop-review-r' THEN 'reviewer'
    WHEN 'self-review-review-1' THEN 'reviewer'
    WHEN 'self-review-review-r' THEN 'reviewer' WHEN 'pipeline-fix-review-1' THEN 'reviewer'
    WHEN 'pipeline-fix-review-r' THEN 'reviewer'
    WHEN 'panel-merger' THEN 'merger'
    WHEN 'fixer' THEN 'panel-fix' WHEN 'minor-fix' THEN 'panel-fix'
    WHEN 'operator-asked' THEN 'implementer' WHEN 'loop-fix' THEN 'implementer'
    WHEN 'self-review-fix' THEN 'implementer'
    WHEN 'pipeline-fix-fix' THEN 'implementer' WHEN 'no-progress-fixer' THEN 'implementer'
    WHEN 'planner-short' THEN 'planner' WHEN 'plan-designer' THEN 'planner' WHEN 'designer' THEN 'planner'
    WHEN 'loop-plan' THEN 'planner' WHEN 'self-review-plan' THEN 'planner'
    WHEN 'pipeline-fix-plan' THEN 'planner'
    ELSE role
  END
$$;
