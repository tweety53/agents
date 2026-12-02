-- 0126_quota_readings.sql: the operator's weekly-quota reading per local day,
-- the cumulative % the Claude usage page showed, entered on the Daily costs
-- view. One row per day, account-wide (the quota is per account, not per
-- project); the primary key is the index every windowed read walks.
CREATE TABLE quota_readings (
    day        date PRIMARY KEY,
    pct        double precision NOT NULL CHECK (pct >= 0 AND pct <= 100),
    updated_at timestamptz NOT NULL DEFAULT now()
);
