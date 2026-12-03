-- 0132_drop_retired_reap_guard_runs.sql: archive guard_runs rows for the
-- guards retired during the reap cleanup (base-sync, dev-stack-fresh, and
-- check-workspace-isolation). Rows carrying a headless model call stay.
INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard IN ('check-dev-stack-fresh', 'check-base-behind', 'sync-base-behind', 'sync-onto-base', 'check-base-moved', 'check-workspace-isolation') AND headless_role IS NULL;
DELETE FROM guard_runs
	WHERE guard IN ('check-dev-stack-fresh', 'check-base-behind', 'sync-base-behind', 'sync-onto-base', 'check-base-moved', 'check-workspace-isolation') AND headless_role IS NULL;
