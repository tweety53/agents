-- 0143_older_issues.sql: a late review's older defects -- `older:` lines,
-- defects the fix diff did not cause -- as rows, so landing files them into
-- a Jira "Older issues" bucket instead of a handoff listing them.
--
-- filed_in is the bucket's issue key, '' until filed: a filing sets it only
-- on an unfiled row, so a rerun never files a row twice.

CREATE TABLE older_issues (
  id         BIGSERIAL PRIMARY KEY,
  change_id  BIGINT NOT NULL REFERENCES changes(id),
  text       TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  filed_in   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX older_issues_change_id ON older_issues (change_id);
