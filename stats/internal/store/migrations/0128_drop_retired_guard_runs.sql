-- 0128_drop_retired_guard_runs.sql: the flow guards page lists only live
-- guards. Every guard_runs row naming a guard of records.RetiredGuards (as
-- that list stands at this migration) moves to archive_guard_runs, as 0090
-- moved its dead guards' rows, then leaves guard_runs; the page reads no
-- other per-guard table. A row carrying a headless model call stays: the
-- role-costs, change-headless and trace reads take its spend from
-- guard_runs, and the page's read-time RetiredGuards filter hides it.
-- archive_guard_runs first takes the two columns
-- guard_runs gained after 0090 created it (0112, 0113), in the same order,
-- so the row copies column for column. Running it twice moves nothing more.
ALTER TABLE archive_guard_runs ADD COLUMN IF NOT EXISTS wait_ms integer;
ALTER TABLE archive_guard_runs ADD COLUMN IF NOT EXISTS bootstrap_ms integer;

CREATE TABLE retired_guard (name TEXT PRIMARY KEY);
INSERT INTO retired_guard (name) VALUES
	('affected-specs'),
	('await-detached'),
	('await-rows'),
	('build-slot-prompt'),
	('capture-workers'),
	('check-finish-preflight'),
	('check-fix-revert'),
	('check-frame-constants'),
	('check-gated-verdicts'),
	('check-guard-calls'),
	('check-loop-dispatch'),
	('check-open-requests'),
	('check-panel-recorded'),
	('check-ui-task-measured'),
	('check-unfinished-work'),
	('check-verify-env'),
	('compose-mockup-frames'),
	('design-repo'),
	('diff-groups'),
	('draft-departures'),
	('end-dispatch-row'),
	('end-stale-dispatch-rows'),
	('live-store-copy'),
	('load-sets'),
	('measure-visual-properties'),
	('merge-panel-findings'),
	('parallel-groups'),
	('pipeline-fix'),
	('plan-triage'),
	('prune-candidates'),
	('rebuild-full-app-suite-zip'),
	('recapture'),
	('recover-guard-incident'),
	('refresh-main-checkout'),
	('remove-change-worktrees'),
	('resolve-visual-screenshots'),
	('run-detached'),
	('run-reproducer'),
	('smoke-keep'),
	('sweep-dispatch-rows'),
	('test-cost'),
	('unchanged'),
	('visual-capture'),
	('visual-verify-pass');

INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard IN (SELECT name FROM retired_guard) AND headless_role IS NULL;
DELETE FROM guard_runs WHERE guard IN (SELECT name FROM retired_guard) AND headless_role IS NULL;

DROP TABLE retired_guard;
