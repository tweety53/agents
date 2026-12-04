-- 0135_restore_workspace_guard_runs.sql: the workspace create/remove guard is
-- live again, so the runs 0134 archived return to guard_runs.
INSERT INTO guard_runs SELECT * FROM archive_guard_runs WHERE guard = 'workspace';
DELETE FROM archive_guard_runs WHERE guard = 'workspace';
