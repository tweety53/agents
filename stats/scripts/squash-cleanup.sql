-- squash-cleanup.sql: one-time move of an existing flow database onto the
-- squashed 0001_schema.sql baseline.
--
-- The migrations directory holds one file, 0001_schema.sql: the schema the
-- old 0001..0147 migrations built, minus the retired tables, columns and
-- functions. A database that applied the old migrations must run this script
-- once, before flowd starts on a binary carrying the squash: it drops what
-- the baseline lacks, normalises the legacy stage, role and severity values
-- the write side now refuses, and leaves schema_migrations holding the single
-- 0001_schema.sql row, so the new binary's migrator applies nothing.
--
-- Landing runbook, from the main checkout, in this order (each step only
-- after the previous one succeeded):
--
--   1. Back up, and stop unless the dump is non-empty:
--        docker exec flow-postgres pg_dump -U flow -Fc flow > ~/flow-backup.dump && test -s ~/flow-backup.dump
--   2. Build and install the new binaries (flowd keeps serving the old one):
--        ./setup.sh global && make -C stats build
--   3. Run this script, then restart at once onto the new binary:
--        docker exec -i flow-postgres psql -U flow -d flow -v ON_ERROR_STOP=1 < stats/scripts/squash-cleanup.sql && make -C stats restart
--
-- Step 3 is the only gap: the old flowd keeps serving until the restart
-- stops it. While this script runs its writes wait on the script's locks;
-- after COMMIT, until the restart, a write naming a dropped column fails
-- back to its caller, and a finding inserted mid-script may keep a
-- non-canonical severity. Land with no /flow session running so the gap
-- carries no writes.
--
-- Every abort names what it found and changes nothing; fix those rows (or
-- extend the maps below) and run step 3 again. To go back, restore step 1's
-- dump, then restart on the pre-squash checkout:
--   docker exec -i flow-postgres pg_restore -U flow -d flow --clean --if-exists --single-transaction < ~/flow-backup.dump

BEGIN;

-- Duplicate dispatch keys would make the new UNIQUE NULLS NOT DISTINCT
-- constraint fail; name them instead.
DO $$
DECLARE dups text;
BEGIN
  SELECT string_agg(format('(%s, %s, %s, %s)', change_id, session_token, dispatch_key, request), ', ')
    INTO dups
    FROM (SELECT change_id, session_token, dispatch_key, request
            FROM dispatches
           GROUP BY change_id, session_token, dispatch_key, request
          HAVING count(*) > 1) d;
  IF dups IS NOT NULL THEN
    RAISE EXCEPTION 'squash-cleanup: duplicate dispatch (change_id, session_token, dispatch_key, request) groups: %', dups;
  END IF;
END $$;

-- Roles: fold an empty role to its policy_role, map the legacy roles, and
-- refuse any role the role_pairs table does not hold.
UPDATE dispatches SET role = policy_role WHERE role = '' AND policy_role IS NOT NULL;

UPDATE dispatches d SET role = m.new
  FROM (VALUES
    ('reviewer', 'panel-reviewer'), ('loop-review-1', 'panel-reviewer'), ('pipeline-fix-review-1', 'panel-reviewer'),
    ('pipeline-fix-review-r', 'panel-rerun'), ('loop-review-r', 'panel-rerun'),
    ('panel-fix', 'fixer'), ('minor-fix', 'fixer'), ('no-progress-fixer', 'fixer'), ('loop-fix', 'fixer'),
    ('pipeline-fix-fix', 'fixer'), ('self-review-fix', 'fixer'),
    ('plan-designer', 'designer'),
    ('planner-short', 'planner'), ('loop-plan', 'planner'), ('pipeline-fix-plan', 'planner'), ('self-review-plan', 'planner'),
    ('self-review-review-1', 'self-review-pass'), ('self-review-review-r', 'self-review-pass'),
    ('runner', 'general'), ('conductor', 'general'), ('red-partner', 'general'), ('panel-merger', 'general'), ('merger', 'general')
  ) AS m(old, new)
 WHERE d.role = m.old;

DO $$
DECLARE bad text;
BEGIN
  SELECT string_agg(DISTINCT format('%L', role), ', ') INTO bad
    FROM dispatches WHERE role NOT IN (SELECT role FROM role_pairs);
  IF bad IS NOT NULL THEN
    RAISE EXCEPTION 'squash-cleanup: dispatch roles outside role_pairs: %', bad;
  END IF;
END $$;

-- Stages: map every legacy stage to one of the seven live keys. Merged stages
-- can share (change_id, command, stage, attempt), so attempts are renumbered
-- per (change_id, command, stage) in start order while the key is lifted.
ALTER TABLE stage_runs DROP CONSTRAINT stage_runs_attempt_key;

UPDATE stage_runs s SET stage = m.new
  FROM (VALUES
    ('plan.session', 'flow.plan'), ('flow.design-approval', 'flow.plan'), ('flow.plan-review', 'flow.plan'),
    ('flow.kickoff', 'flow.plan'), ('flow.brainstorm', 'flow.plan'), ('flow.create-artifacts', 'flow.plan'),
    ('flow.writing-plans', 'flow.plan'), ('flow.decide', 'flow.plan'), ('flow.resolve-change', 'flow.plan'),
    ('flow.load-context', 'flow.implement'), ('flow.pipeline-fix', 'flow.implement'),
    ('flow.isolate-workspace', 'flow.implement'), ('flow.document-fix', 'flow.implement'),
    ('flow.sdd-tdd', 'flow.implement'),
    ('do.sdd-tdd', 'flow.implement'), ('do.load-context', 'flow.implement'), ('do.isolate-workspace', 'flow.implement'),
    ('do.document-fix', 'flow.implement'), ('do.workspace-export', 'flow.implement'), ('do.state-gate', 'flow.implement'),
    ('flow.review-panel', 'flow.review'), ('do.review-panel', 'flow.review'),
    ('flow.visual-verify', 'flow.verify'), ('flow.stage-diff', 'flow.verify'), ('flow.run-instructions', 'flow.verify'),
    ('flow.write-in-progress', 'flow.verify'),
    ('do.lint-and-test', 'flow.verify'), ('do.stage-diff', 'flow.verify'), ('do.run-instructions', 'flow.verify'),
    ('do.write-in-progress', 'flow.verify'), ('finish.write-in-progress', 'flow.verify'),
    ('flow.preflight', 'flow.land'), ('flow.unfinished-work-gate', 'flow.land'), ('flow.landing-question', 'flow.land'),
    ('flow.preserve-sessions', 'flow.land'), ('flow.commit-two', 'flow.land'), ('flow.landing-routes', 'flow.land'),
    ('flow.commit-archive', 'flow.land'), ('flow.sync-archive', 'flow.land'), ('flow.push-archive', 'flow.land'),
    ('finish.preflight', 'flow.land'), ('finish.unfinished-work-gate', 'flow.land'),
    ('finish.landing-question', 'flow.land'), ('finish.preserve-sessions', 'flow.land'),
    ('finish.commit-two', 'flow.land'), ('finish.landing-routes', 'flow.land'), ('finish.commit-archive', 'flow.land'),
    ('finish.push-archive', 'flow.land'), ('finish.sync-archive', 'flow.land'), ('finish.move-in-review', 'flow.land'),
    ('flow.verify-merge', 'flow.cleanup'), ('flow.write-finished', 'flow.cleanup'),
    ('flow.refresh-main-checkout', 'flow.cleanup'), ('flow.verify-cleanup', 'flow.cleanup'),
    ('finish.verify-merge', 'flow.cleanup'), ('finish.write-finished', 'flow.cleanup'),
    ('finish.verify-cleanup', 'flow.cleanup'), ('finish.cleanup', 'flow.cleanup'),
    ('finish.self-review', 'flow.self-review')
  ) AS m(old, new)
 WHERE s.stage = m.old;

UPDATE stage_runs SET stage = 'flow.plan' WHERE stage LIKE 'start.%';

DO $$
DECLARE bad text;
BEGIN
  SELECT string_agg(DISTINCT format('%L', stage), ', ') INTO bad
    FROM stage_runs
   WHERE stage NOT IN ('flow.plan', 'flow.implement', 'flow.review', 'flow.verify',
                       'flow.land', 'flow.self-review', 'flow.cleanup');
  IF bad IS NOT NULL THEN
    RAISE EXCEPTION 'squash-cleanup: stages outside the seven live keys: %', bad;
  END IF;
END $$;

UPDATE stage_runs s SET attempt = r.n
  FROM (SELECT id, row_number() OVER (PARTITION BY change_id, command, stage ORDER BY started_at, attempt, id) AS n
          FROM stage_runs WHERE change_id IS NOT NULL) r
 WHERE s.id = r.id AND s.attempt <> r.n;

ALTER TABLE stage_runs ADD CONSTRAINT stage_runs_attempt_key UNIQUE (change_id, command, stage, attempt);

-- Severities: lowercase critical / important / minor.
UPDATE findings SET severity = CASE
    WHEN lower(btrim(severity)) IN ('critical', 'blocking', 'severe') THEN 'critical'
    WHEN lower(btrim(severity)) IN ('important', 'major', 'high', 'medium', 'moderate') THEN 'important'
    ELSE 'minor'
  END
 WHERE severity NOT IN ('critical', 'important', 'minor');

-- Retired tables, after the foreign key that references change_repos.
ALTER TABLE stage_runs DROP CONSTRAINT IF EXISTS stage_runs_repo_root_fk;
DROP TABLE IF EXISTS
  guard_verdicts, incidents, hazards, suite_run_tests, suite_runs, guard_substitutions, spec_lastruns,
  policy_grants, confidence_estimates, skill_loads, archive_guard_runs, archive_guard_runs_20261120,
  archive_guard_verdicts, archive_guard_substitutions, archive_incidents, archive_flow_settings,
  archive_flow_learning_topics, session_activity, change_task_counts, panel_mutations, change_summaries,
  hook_runs, finding_patterns, change_repos, harvest_backfills, verify_runs, session_token_giveups,
  older_issues;

-- Retired indexes, unread since the harvester's time-split and token search left.
DROP INDEX IF EXISTS dispatches_time_split_pending, stage_runs_time_split_pending,
  stage_runs_unresolved_session_token;

-- Retired triggers and functions.
DROP TRIGGER IF EXISTS stage_runs_reset_parent_split ON stage_runs;
DROP FUNCTION IF EXISTS reset_parent_split();
DROP FUNCTION IF EXISTS canonical_slot(text);
DROP FUNCTION IF EXISTS dispatch_class(text);
DROP FUNCTION IF EXISTS canonical_severity(text);

-- Retired columns (their indexes, checks and foreign keys go with them).
ALTER TABLE changes
  DROP COLUMN IF EXISTS artifact_url, DROP COLUMN IF EXISTS planning_effort,
  DROP COLUMN IF EXISTS review_panel_roster, DROP COLUMN IF EXISTS models;
ALTER TABLE projects DROP COLUMN IF EXISTS first_seen;
ALTER TABLE dispatches
  DROP COLUMN IF EXISTS end_written_at, DROP COLUMN IF EXISTS round_base, DROP COLUMN IF EXISTS cause_detail,
  DROP COLUMN IF EXISTS policy_role, DROP COLUMN IF EXISTS notes, DROP COLUMN IF EXISTS diff_base,
  DROP COLUMN IF EXISTS pair_pick, DROP COLUMN IF EXISTS request_key;
ALTER TABLE findings DROP COLUMN IF EXISTS deferral_category, DROP COLUMN IF EXISTS regression_of;
ALTER TABLE guard_runs DROP COLUMN IF EXISTS bootstrap_ms, DROP COLUMN IF EXISTS wait_ms;
ALTER TABLE self_review_findings DROP COLUMN IF EXISTS blast_radius;
ALTER TABLE change_files DROP COLUMN IF EXISTS id, DROP COLUMN IF EXISTS saved_at;
ALTER TABLE stage_runs
  DROP COLUMN IF EXISTS parent_split, DROP COLUMN IF EXISTS jira_key, DROP COLUMN IF EXISTS project_key;

-- The dispatch key: request_key's COALESCE(request, 0) gives way to NULLS NOT DISTINCT.
ALTER TABLE dispatches DROP CONSTRAINT IF EXISTS dispatches_key_key;
ALTER TABLE dispatches ADD CONSTRAINT dispatches_key_key
  UNIQUE NULLS NOT DISTINCT (change_id, session_token, dispatch_key, request);

-- Indexes later migrations add, so the cleaned schema matches a migrated one
-- (each migration creates its index IF NOT EXISTS and re-runs harmlessly).
CREATE INDEX IF NOT EXISTS dispatches_agent_id ON dispatches (agent_id);

-- The migrator now knows one file.
DELETE FROM schema_migrations;
INSERT INTO schema_migrations (filename) VALUES ('0001_schema.sql');

COMMIT;
