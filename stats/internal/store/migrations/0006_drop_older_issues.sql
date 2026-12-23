-- IF EXISTS: scripts/squash-cleanup.sql already drops the table.
DROP TABLE IF EXISTS older_issues;
DELETE FROM guard_runs WHERE guard = 'older-file';
