-- The harvester ends, extends and reopens an Antigravity subagent's rows by
-- agent id (Store.EndAgentDispatch, Store.ReopenAgentDispatch), open or ended.
CREATE INDEX IF NOT EXISTS dispatches_agent_id ON dispatches (agent_id);
