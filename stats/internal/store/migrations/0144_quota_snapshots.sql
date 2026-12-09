-- 0144_quota_snapshots.sql: the account's weekly-quota % as the Claude Code
-- status line reports it, snapshotted at most hourly by `flow quota snapshot`
-- and kept as history; the primary key is the index every windowed read and
-- the latest-snapshot read walk. Manual entry is gone: each quota_readings row
-- r(D) carries over as a snapshot at noon UTC of D-1 -- the old view gave
-- r(D+1)-r(D) to day D, the new one gives last(D)-last(D-1), so r(D) is the
-- last snapshot of D-1; noon stays inside that local day for any zone within
-- 11 hours of UTC, and today's reading never lands in the future -- then
-- quota_readings is dropped.
CREATE TABLE quota_snapshots (
    taken_at timestamptz PRIMARY KEY,
    pct      double precision NOT NULL CHECK (pct >= 0 AND pct <= 100)
);

INSERT INTO quota_snapshots (taken_at, pct)
SELECT (day - 1 + time '12:00') AT TIME ZONE 'UTC', pct FROM quota_readings;

DROP TABLE quota_readings;
