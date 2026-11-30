-- 0124_harvest_offsets_agent_id.sql: what the live state board needs to see
-- a resumed agent. last_record_at is the latest record instant the harvester
-- read from a transcript (CommitHarvestBatch), the agent's own write time
-- rather than the harvest's, so an ended dispatch whose agent wrote past the
-- row's end is running again; NULL until a batch carrying a record commits.
-- The index is the agent id a subagent transcript's path names
-- (<session>/subagents/agent-<id>.jsonl), so the board finds an ended
-- dispatch's transcript by its agent_id without scanning every harvested
-- path; NULL for a main-session transcript.
ALTER TABLE harvest_offsets ADD COLUMN IF NOT EXISTS last_record_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS harvest_offsets_agent_id ON harvest_offsets ((substring(transcript_path FROM '/agent-([0-9a-z]+)\.jsonl$')));
