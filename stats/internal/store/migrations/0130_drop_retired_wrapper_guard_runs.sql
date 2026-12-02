-- 0130_drop_retired_wrapper_guard_runs.sql: the guards records.RetiredGuards
-- gained after 0129 ran move their guard_runs rows to archive_guard_runs
-- exactly as 0128 moved the rest; a row carrying a headless model call stays.
-- Running it twice moves nothing more.
INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard IN ('pre-existing-failure', 'implement-change', 'verify-change', 'close-task', 'write-panel-diff') AND headless_role IS NULL;
DELETE FROM guard_runs
	WHERE guard IN ('pre-existing-failure', 'implement-change', 'verify-change', 'close-task', 'write-panel-diff') AND headless_role IS NULL;
