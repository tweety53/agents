-- 0146_finding_dispatch.sql: link a finding to the panel dispatch that
-- raised it when the caller gave no dispatch seq.
--
-- Panel dispatches are recorded by the dispatch hook, so the coordinator
-- recording findings never sees their seq. A panel dispatch's key is
-- panel-<round>-<slots> and its slot column holds the canonical slots it
-- ran, joined by '+'; a finding carries its round and canonical slot. The
-- one panel-reviewer or panel-rerun dispatch of the finding's change whose
-- key names that round and whose slots include that slot raised it. A key
-- renamed -stopped- by a re-begin is the aborted attempt, not the raiser.
-- No match, or more than one, is NULL: the link is recorded only where it
-- is certain.
CREATE OR REPLACE FUNCTION finding_dispatch(change bigint, rnd int, slot text) RETURNS bigint
LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN count(*) = 1 THEN min(d.id) END
  FROM dispatches d
  WHERE d.change_id = $1
    AND d.role IN ('panel-reviewer', 'panel-rerun')
    AND $3 = ANY (string_to_array(d.slot, '+'))
    AND d.dispatch_key LIKE 'panel-' || $2 || '-%'
    AND d.dispatch_key NOT LIKE '%-stopped-%'
$$;

-- Backfill: findings recorded before this rule with no dispatch. A second
-- run finds nothing left to link that the rule can resolve.
UPDATE findings f
SET dispatch_id = finding_dispatch(f.change_id, f.round, f.slot)
WHERE f.dispatch_id IS NULL
  AND finding_dispatch(f.change_id, f.round, f.slot) IS NOT NULL;
