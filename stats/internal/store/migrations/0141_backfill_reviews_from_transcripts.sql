-- 0141_backfill_reviews_from_transcripts.sql: review-panel agents of
-- kan-1169-templates-perf that 0138 and 0140 left as "other".
--
-- Their stage-run descriptions are a bare panel-<round>-<slot>, recorded
-- before 2026-12-03 11:19:12+00, so the description cannot tell a first
-- review from a re-run and 0138's rule gives them no role. Each agent's own
-- session transcript names its role (the dispatch's Role: line), its request
-- (the -r<n> worktree it reviewed) and the model that served it; the list
-- below carries only those, by agent id. Every other rule is 0138's: the
-- first stage run holding the agent, the coordinator token and session,
-- effort from the agent type or its one served effort, zero length at that
-- run's start, no cost, -backfilled-<seq> on a taken key. An agent a row
-- already names, or whose stored description is not its listed key, is
-- skipped, so a second run adds nothing.
-- Unlike 0138 and 0140, it deliberately does not hold back an agent with an
-- open stage run: every listed agent's runs have ended.

WITH t (agent, role, key, request, model) AS (VALUES
  ('a070d2fcb4ad75ae1', 'panel-reviewer', 'panel-29-primary', 47, 'opus'),
  ('a07b12c9c8dbad15c', 'panel-rerun', 'panel-39-security', 57, 'sonnet'),
  ('a0d090e34e5dd1c76', 'panel-rerun', 'panel-39-primary', 57, 'opus'),
  ('a1405cd1f94f8c459', 'panel-reviewer', 'panel-24-test-sanity', 46, 'sonnet'),
  ('a1ff061bcd1425df6', 'panel-rerun', 'panel-32-primary', 48, 'opus'),
  ('a213d9f35bf94fc32', 'panel-rerun', 'panel-36-test-sanity', 51, 'sonnet'),
  ('a28aded83ba0bba86', 'panel-rerun', 'panel-36-primary', 51, 'opus'),
  ('a2b3b5b93a69ae626', 'panel-rerun', 'panel-17-primary', 30, 'opus'),
  ('a36fd7f763e8c64a6', 'panel-rerun', 'panel-37-test-sanity', 51, 'sonnet'),
  ('a383823e15022e954', 'panel-rerun', 'panel-23-primary', 43, 'opus'),
  ('a3d2385e221eee558', 'panel-rerun', 'panel-40-primary', 57, 'opus'),
  ('a40545d2e8d74ba51', 'panel-reviewer', 'panel-16-primary', 30, 'opus'),
  ('a5fb5dc1a7b5773ee', 'panel-reviewer', 'panel-21-primary', 42, 'opus'),
  ('a6c97bb95783340bb', 'panel-rerun', 'panel-28-primary', 44, 'opus'),
  ('a746272e4a46cbcdb', 'panel-reviewer', 'panel-33-primary', 52, 'opus'),
  ('a752501b6cf426b6b', 'panel-reviewer', 'panel-19-test-sanity', 36, 'sonnet'),
  ('a7798481f60eee3be', 'panel-reviewer', 'panel-38-security', 57, 'opus'),
  ('a7aa5cbe28864342c', 'panel-reviewer', 'panel-14-failure-modes', 29, 'sonnet'),
  ('a7d89c859d14534c7', 'panel-rerun', 'panel-30-primary', 47, 'sonnet'),
  ('a7f6019efb110e091', 'panel-rerun', 'panel-34-primary', 52, 'opus'),
  ('a86ab9cabf69c336b', 'panel-rerun', 'panel-32-test-sanity', 48, 'sonnet'),
  ('a887b382763c47c15', 'panel-reviewer', 'panel-26-test-sanity', 44, 'sonnet'),
  ('a90a69573083e4b56', 'panel-rerun', 'panel-15-failure-modes', 29, 'opus'),
  ('a9256a934f0f9ecb1', 'panel-reviewer', 'panel-19-primary', 36, 'sonnet'),
  ('a926efaf0144c6717', 'panel-rerun', 'panel-40-security', 57, 'sonnet'),
  ('a988bf8977d9c49d8', 'panel-reviewer', 'panel-31-test-sanity', 48, 'sonnet'),
  ('a9d37930b3b2949f3', 'panel-reviewer', 'panel-22-primary', 43, 'sonnet'),
  ('a9df79116aefaa3b0', 'panel-rerun', 'panel-27-primary', 45, 'opus'),
  ('aa2d03c329fdd7b4c', 'panel-reviewer', 'panel-24-primary', 46, 'sonnet'),
  ('aaa6679c840f46947', 'panel-reviewer', 'panel-38-primary', 57, 'opus'),
  ('ab1deaf4609a8dca5', 'panel-rerun', 'panel-18-primary', 30, 'opus'),
  ('ab995d59dcddfc018', 'panel-reviewer', 'panel-35-test-sanity', 51, 'opus'),
  ('ac32b85bb8a78a471', 'panel-rerun', 'panel-30-test-sanity', 47, 'sonnet'),
  ('ac3e0e546ed75f15b', 'panel-reviewer', 'panel-14-primary', 29, 'opus'),
  ('ace3fe1a94bb1dd4a', 'panel-reviewer', 'panel-31-primary', 48, 'opus'),
  ('ad48b0bf26de3c856', 'panel-reviewer', 'panel-25-primary', 45, 'sonnet'),
  ('adc8198b32510d809', 'panel-reviewer', 'panel-29-test-sanity', 47, 'sonnet'),
  ('adf26be9cf59a807b', 'panel-reviewer', 'panel-21-test-sanity', 42, 'sonnet'),
  ('ae3ca71cdb292ffd4', 'panel-rerun', 'panel-20-primary', 36, 'opus'),
  ('aeb103a96189be9bc', 'panel-rerun', 'panel-15-primary', 29, 'opus'),
  ('aeb48ae9f2a008e21', 'panel-reviewer', 'panel-12-primary', 28, 'opus'),
  ('af441d13409e2be04', 'panel-reviewer', 'panel-26-primary', 44, 'sonnet'),
  ('affc468526b315b23', 'panel-rerun', 'panel-13-primary', 28, 'opus')
), b AS (
  SELECT sr.change_id, sr.id AS sr_id, sr.started_at, sr.session_id, sr.harness, e.key AS agent, e.value AS v
  FROM stage_runs sr, jsonb_each(sr.metrics->'dispatches') e
  WHERE jsonb_typeof(sr.metrics->'dispatches') = 'object'
    AND e.key IN (SELECT agent FROM t)
), firsts AS (
  SELECT DISTINCT ON (agent) * FROM b ORDER BY agent, started_at, sr_id
), parsed AS (
  SELECT f.change_id, f.agent, f.sr_id, f.session_id, f.started_at, t.role, t.key, t.request, t.model,
    'cc-' || f.session_id || '-main' AS token,
    substring(t.key from '^panel-[0-9]+-([a-z][a-z0-9+-]*)$') AS slot,
    COALESCE(substring(f.v->>'agent_type' from '^flow-(low|medium|high|xhigh|max)$'),
      (SELECT min(k) FROM jsonb_object_keys(
        CASE WHEN jsonb_typeof(f.v->'signals'->'served_efforts') = 'object' THEN f.v->'signals'->'served_efforts' ELSE '{}'::jsonb END) k
       HAVING count(*) = 1)) AS effort
  FROM firsts f JOIN t ON t.agent = f.agent
  WHERE f.harness = 'claude-code' AND f.session_id IS NOT NULL
    AND f.v->>'description' = t.key
    AND NOT EXISTS (SELECT 1 FROM dispatches d WHERE d.agent_id = f.agent)
), numbered AS (
  SELECT p.*,
    (SELECT COALESCE(max(d.seq), 0) FROM dispatches d WHERE d.change_id = p.change_id)
      + row_number() OVER (PARTITION BY p.change_id ORDER BY p.started_at, p.agent) AS seq,
    row_number() OVER (PARTITION BY p.change_id, p.token, p.key, p.request ORDER BY p.started_at, p.agent) AS key_rank
  FROM parsed p
  WHERE p.effort IS NOT NULL
)
INSERT INTO dispatches (
  change_id, stage_run_id, seq, role, slot, model, outcome, session_token, started_at, ended_at,
  time_split, metrics, notes, agent_id, dispatch_key, effort, session_id, request, policy_role
)
SELECT n.change_id, n.sr_id, n.seq, n.role, canonical_slot(n.slot), n.model, 'completed', n.token,
  n.started_at, n.started_at, 'null'::jsonb, '{}'::jsonb,
  'backfilled by 0141 from session transcripts: ' || n.key,
  n.agent,
  CASE WHEN n.key_rank = 1 AND NOT EXISTS (
         SELECT 1 FROM dispatches d
         WHERE d.change_id = n.change_id AND d.session_token = n.token AND d.dispatch_key = n.key
           AND d.request_key = n.request)
       THEN n.key ELSE n.key || '-backfilled-' || n.seq END,
  n.effort, n.session_id, n.request, n.role
FROM numbered n;
