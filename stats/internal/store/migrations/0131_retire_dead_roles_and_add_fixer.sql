-- 0131_retire_dead_roles_and_add_fixer.sql: retire plan-designer,
-- no-progress-fixer, loop-*, panel-fix and minor-fix; add the single fixer
-- role seeded with implementer's allowed pairs. Historical dispatch rows keep
-- their stored role and dispatch_class keeps folding them.
INSERT INTO role_pairs (role, tier, pair, position)
SELECT 'fixer', rp.tier, rp.pair, rp.position
FROM role_pairs rp
WHERE rp.role = 'implementer'
ON CONFLICT DO NOTHING;

DELETE FROM role_pairs
WHERE role IN (
  'plan-designer', 'no-progress-fixer',
  'loop-plan', 'loop-fix', 'loop-review-1', 'loop-review-r',
  'panel-fix', 'minor-fix'
);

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
    WHEN 'runner' THEN 'verifier' WHEN 'visual-verifier' THEN 'verifier'
    ELSE role
  END
$$;
