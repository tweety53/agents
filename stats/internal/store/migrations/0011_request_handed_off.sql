-- A handed-off request's branch is pushed for a pull request or a manual
-- landing; pr_url is NULL when it has no pull request.
ALTER TABLE requests DROP CONSTRAINT requests_outcome_check;
ALTER TABLE requests ADD CONSTRAINT requests_outcome_check
    CHECK (outcome IN ('landed', 'handed-off', 'answered', 'dropped'));
ALTER TABLE requests ADD COLUMN pr_url text;
