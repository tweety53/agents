-- The Time & cost breakdown was the time split's only reader;
-- dispatch_stage_run has no caller.
DROP TRIGGER dispatches_reset_time_split ON dispatches;
DROP TRIGGER stage_runs_reset_time_split ON stage_runs;
DROP FUNCTION reset_time_split();
ALTER TABLE dispatches DROP COLUMN time_split;
ALTER TABLE stage_runs DROP COLUMN time_split;
DROP FUNCTION dispatch_stage_run(bigint, text, timestamp with time zone);
