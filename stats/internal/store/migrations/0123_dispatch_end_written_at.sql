-- 0123_dispatch_end_written_at.sql: when an end was last written onto a
-- dispatch row. EndDispatch stamps it on every end and refuses a journal
-- replay of an end recorded before it (ErrDispatchEndSuperseded); ended_at
-- cannot order the two, since a re-point leaves a closed row's ended_at as
-- it was. A row closed before this column carries its ended_at, the
-- earliest its last end can have been written; an open row stays NULL.
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS end_written_at TIMESTAMPTZ;
UPDATE dispatches SET end_written_at = ended_at WHERE end_written_at IS NULL AND ended_at IS NOT NULL;
