-- 0124_harvest_offsets_agent_id.sql: the agent id a subagent transcript's
-- path names (<session>/subagents/agent-<id>.jsonl), so the live state board
-- finds an ended dispatch's transcript by its agent_id without scanning every
-- harvested path: a resumed agent is still running while its transcript is
-- harvested past its row's end. NULL for a main-session transcript.
CREATE INDEX IF NOT EXISTS harvest_offsets_agent_id ON harvest_offsets ((substring(transcript_path FROM '/agent-([0-9a-z]+)\.jsonl$')));
