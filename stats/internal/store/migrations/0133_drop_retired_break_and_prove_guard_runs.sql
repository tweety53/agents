-- 0133_drop_retired_break_and_prove_guard_runs.sql: archive guard_runs rows
-- for break-and-prove and throwaway-worktree, retired in 6e26e2f2e. Rows
-- carrying a headless model call stay.
INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard IN ('break-and-prove', 'throwaway-worktree') AND headless_role IS NULL;
DELETE FROM guard_runs
	WHERE guard IN ('break-and-prove', 'throwaway-worktree') AND headless_role IS NULL;
