-- 0134_drop_retired_workspace_guard_runs.sql: archive guard_runs rows for the
-- workspace create/remove guard, which nothing invokes. Rows carrying a
-- headless model call stay.
INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard = 'workspace' AND headless_role IS NULL;
DELETE FROM guard_runs
	WHERE guard = 'workspace' AND headless_role IS NULL;
