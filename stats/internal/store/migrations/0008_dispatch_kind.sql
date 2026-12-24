-- What a dispatch key says, as columns: records.ParseKey fills them when a row
-- is begun. Here they are read once from the stored keys, which use older
-- shapes too; what no shape covers takes its role's kind, else 'other'.
-- Some old shapes count otherwise on the state board than the current ones of
-- their kind: a NULL round or a part of their own keeps them apart.
ALTER TABLE dispatches
	ADD COLUMN kind text,
	ADD COLUMN round integer,
	ADD COLUMN part text,
	ADD COLUMN attempt integer NOT NULL DEFAULT 1;

WITH keyed AS (
	SELECT id, role, task_id, slot, COALESCE(dispatch_key, '') AS k,
		role IN ('panel-reviewer', 'panel-rerun') AS reviewer
	FROM dispatches
), kinds AS (
	SELECT id, task_id, slot, k, CASE
		WHEN k ~ '^self-review-' THEN 'self-review'
		-- A lint and test list's rerun, or its fix, after a fix round.
		WHEN k ~ '^verify-fix-[0-9]' OR (k ~ '^visual-verify-fix-[0-9]' AND role <> 'visual-verifier') THEN 'other'
		WHEN k ~ '^recommit-[0-9]' OR k ~ '^tasks?-.*-recommit-[0-9]+$' THEN 'recommit'
		WHEN k ~ '^tasks?-[0-9].*-fix(-|$)' AND k !~ '^tasks?-[0-9+]+-(implementer|reviewer)-fix-[0-9]+$'
			AND NOT reviewer THEN 'fix'
		WHEN k ~ '^tasks?-[0-9]' THEN 'task'
		WHEN k ~ '^full-suite-fix-[0-9]' THEN 'test-fix'
		WHEN k ~ '^operator-[0-9]+[a-z]?$' THEN 'operator'
		WHEN k ~ '^explore-[0-9]' THEN 'explore'
		WHEN k ~ '^design(er)?-[0-9]+$' THEN 'designer'
		WHEN k ~ '^triage-[0-9]' THEN 'triage'
		WHEN k ~ '^qa-' THEN 'qa'
		WHEN k ~ '^graph-check-' THEN 'graph-check'
		WHEN reviewer AND k ~ '^fix-' THEN 'fix-review'
		WHEN reviewer THEN 'panel'
		WHEN role = 'visual-verifier' THEN 'visual-verify'
		WHEN role IN ('implementer', 'fixer') THEN CASE
			WHEN k ~ '^test-fix-' THEN 'test-fix'
			WHEN k ~ '^minor-fix' OR k ~ '^panel-[0-9]+-minor-fix' THEN 'minor-fix'
			WHEN k ~ '^panel-fix' OR k ~ '^panel-[0-9]+-fix' OR (role = 'fixer' AND k ~ '^panel') THEN 'panel-fix'
			WHEN role = 'fixer' OR k ~ '(^|-)fix(-|$)' THEN 'fix'
			ELSE 'task'
		END
		WHEN role = 'explorer' THEN 'explore'
		WHEN role = 'designer' THEN 'designer'
		WHEN role = 'qa-tester' THEN 'qa'
		WHEN role = 'graph-checker' THEN 'graph-check'
		WHEN role = 'operator-asked' THEN 'operator'
		WHEN role = 'self-review-pass' THEN 'self-review'
		-- 'general' ran verify lists, mergers and conductors, which are no triage.
		ELSE 'other'
	END AS kind
	FROM keyed
), slots(names) AS (
	SELECT '(?:primary|principles|test-proof|test-sanity|performance|failure-modes|security|mutation|call-efficiency|code-review-low|simple-reviewer|bugbot)'
), parsed AS (
	SELECT id, kind,
		CASE kind
			WHEN 'task' THEN substring(k FROM '^tasks?-[0-9].*-fix-([0-9]{1,9})')
			WHEN 'recommit' THEN substring(k FROM '^recommit-[0-9]+-([0-9]{1,9})')
			WHEN 'operator' THEN substring(k FROM '^operator-([0-9]{1,9})')
			WHEN 'explore' THEN substring(k FROM '^explore-([0-9]{1,9})')
			WHEN 'designer' THEN substring(k FROM '^design(?:er)?-([0-9]{1,9})$')
			WHEN 'triage' THEN substring(k FROM '^triage-([0-9]{1,9})')
			WHEN 'qa' THEN substring(k FROM '^qa-(?:checklist-)?([0-9]{1,9})')
			WHEN 'graph-check' THEN substring(k FROM '^graph-check-([0-9]{1,9})')
			WHEN 'fix-review' THEN substring(k FROM '^fix-(?:review-)?([0-9]{1,9})')
			WHEN 'panel' THEN substring(k FROM '^panel-([0-9]{1,9})-')
			WHEN 'test-fix' THEN substring(k FROM '-fix-([0-9]{1,9})')
			WHEN 'minor-fix' THEN substring(k FROM '^(?:minor-fix|panel)-([0-9]{1,9})')
			WHEN 'panel-fix' THEN substring(k FROM '^panel-(?:fix-)?(?:round-|r)?([0-9]{1,9})')
			WHEN 'fix' THEN substring(k FROM '^fix-([0-9]{1,9})')
			WHEN 'visual-verify' THEN COALESCE(
				(substring(k FROM '^visual-verify-fix-?([0-9]{1,8})')::int + 1)::text,
				substring(k FROM '^visual-verify-([0-9]{1,9})'),
				'1')
			WHEN 'self-review' THEN substring(k FROM '^self-review-.*-(?:review-|fix-v?)([0-9]{1,9})$')
			WHEN 'other' THEN substring(k FROM '^(?:visual-)?verify-fix-([0-9]{1,9})')
		END::int AS round,
		CASE
			-- The task ids of a row recorded without one. task_id stays NULL:
			-- the board counts committed tasks from it.
			WHEN kind IN ('task', 'recommit') AND task_id IS NULL
				THEN substring(k FROM '^(?:tasks?|recommit)-([0-9]+(?:\+[0-9]+)*)(?:-|$)')
			-- What the slot does not say, so that slot and part tell two reviews
			-- of one round apart as the key did; a recorded slot did so alone.
			WHEN kind = 'panel' THEN NULLIF(concat_ws('-',
				CASE WHEN k ~ '^panel-(rerun-|r[0-9]|[0-9]+r)' THEN 'rerun' END,
				CASE WHEN slot IS NULL THEN COALESCE(
					substring(k FROM '^panel-(?:rerun-)?r?[0-9]+(?:r[0-9]*)?-' || names || '(?:\+' || names || ')*-(.+)$'),
					substring(k FROM '^panel-(?:rerun-)?r?[0-9]+(?:r[0-9]*)?-(?!' || names || '(?:\+' || names || ')*(?:-|$))(.+)$')) END), '')
			WHEN kind = 'minor-fix' AND k ~ '^panel-' THEN 'panel'
			WHEN k ~ '^full-suite-fix-[0-9]+$' THEN 'full-suite'
			WHEN kind = 'self-review' AND k <> '' THEN CASE
				WHEN k !~ '^self-review-' THEN 'unnamed'
				WHEN k !~ '-pass$' THEN 'review' END
			WHEN kind = 'panel-fix' THEN COALESCE(
				substring(k FROM '^panel-fix-(?:round-)?[0-9]+-(.+)$'),
				substring(k FROM '^panel-[0-9]+-(fix.*)$'))
			WHEN kind = 'fix' THEN substring(k FROM '^fix-[0-9]+-(?!implementer)(.+)$')
			WHEN kind = 'visual-verify' THEN NULLIF(concat_ws(' · ',
				'after fix ' || substring(k FROM '^visual-verify-fix-([0-9]{1,8})'),
				COALESCE(
					substring(k FROM '^visual-verify-(?:fix-?)?[0-9]+[a-z]?-(.+)$'),
					substring(k FROM '^visual-verify-(?!fix-?[0-9])([^0-9].*)$'))), '')
		END AS part,
		CASE kind
			WHEN 'panel' THEN substring(k FROM '^panel-(?:rerun-)?r?[0-9]+(?:r[0-9]*)?-(' || names || '(?:\+' || names || ')*)(?:-|$)')
		END AS slot
	FROM kinds, slots
)
UPDATE dispatches d
SET kind = p.kind, round = p.round, part = p.part, slot = COALESCE(d.slot, p.slot)
FROM parsed p
WHERE p.id = d.id;

ALTER TABLE dispatches
	ALTER COLUMN kind SET NOT NULL,
	DROP CONSTRAINT dispatches_key_key,
	ADD CONSTRAINT dispatches_key_key UNIQUE NULLS NOT DISTINCT (change_id, session_token, dispatch_key, request, attempt);

-- The latest panel dispatch of a round and slot.
CREATE OR REPLACE FUNCTION finding_dispatch(change bigint, rnd integer, slot text) RETURNS bigint
	LANGUAGE sql STABLE
	AS $_$
  SELECT d.id
  FROM dispatches d
  WHERE d.change_id = $1
    AND d.kind = 'panel'
    AND d.round = $2
    AND $3 = ANY (string_to_array(d.slot, '+'))
  ORDER BY d.started_at DESC, d.id DESC
  LIMIT 1
$_$;
