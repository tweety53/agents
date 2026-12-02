-- 0129_drop_retired_visual_capture_runs.sql: visual-capture joined
-- records.RetiredGuards after 0128 ran, so its guard_runs rows move to
-- archive_guard_runs exactly as 0128 moved the rest; a row carrying a
-- headless model call stays. Running it twice moves nothing more.
INSERT INTO archive_guard_runs SELECT * FROM guard_runs
	WHERE guard = 'visual-capture' AND headless_role IS NULL;
DELETE FROM guard_runs WHERE guard = 'visual-capture' AND headless_role IS NULL;
