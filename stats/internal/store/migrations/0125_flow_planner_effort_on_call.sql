-- 0125_flow_planner_effort_on_call.sql: the four flow-planner-<effort> agent
-- types merged into one flow-planner type whose effort is set on the call, so
-- a planner pair is spelled like an Explore or Plan pair: <model>/flow-planner@<effort>.
-- Only the spelling changes; every role keeps its pairs in their position.
UPDATE role_pairs
SET pair = regexp_replace(pair, '/flow-planner-([a-z]+)$', '/flow-planner@\1')
WHERE pair ~ '/flow-planner-[a-z]+$';
