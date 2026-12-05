-- 0138_backfill_unrecorded_reviews.sql: a review-panel agent whose row a
-- later begin under the same key took over (0137) gets a row of its own
-- again, read from the stage runs' metrics.dispatches buckets.
--
-- An agent qualifies when no row of any change names it, none of its
-- stage runs is still open, and its bucket's description opens with a
-- panel key, panel-<round>-<slot> (a mutation, fix or merger slot is no
-- review). Its role is the description's word -- re-review,
-- re-run or rerun is panel-rerun, review is panel-reviewer -- else, for an
-- agent begun since dispatch keys were numbered per request
-- (2026-12-03 11:19:12 UTC), round 1 is the request's first review
-- (panel-reviewer) and a later round its re-run (panel-rerun). Before
-- then rounds ran across requests, so a bare key says neither and the
-- agent stays unrecorded.
--
-- The row takes the bucket's model, the effort its flow-<effort> type
-- names, else the one effort it was served -- an agent with neither stays
-- unrecorded, an effort is never guessed -- the request its description
-- names ("request N" or "(rN)"), else none (a run's request is not the
-- agent's), and the coordinator's session
-- token (cc-<session>-main) on a Claude Code run, the only harness whose
-- buckets these are. Its duration is unknown, so it starts and ends at its
-- first bucket's run's start (zero length) with a JSON-null time split
-- (no transcript to split, kept out of the split queue), links to that
-- run (an agent in several changes' runs gets one row, at its first), and carries no cost: the cost stays in the buckets, read by agent id, so
-- nothing counts twice. A key its change already holds for that token and
-- request takes a -backfilled-<seq> suffix.

WITH b AS (
  SELECT sr.change_id, sr.id AS sr_id, sr.started_at, sr.ended_at, sr.request_n, sr.session_id, sr.harness,
         e.key AS agent, e.value AS v
  FROM stage_runs sr, jsonb_each(sr.metrics->'dispatches') e
  WHERE jsonb_typeof(sr.metrics->'dispatches') = 'object'
), lost AS (
  SELECT * FROM b
  WHERE NOT EXISTS (SELECT 1 FROM dispatches d WHERE d.agent_id = b.agent)
    AND NOT EXISTS (SELECT 1 FROM b o WHERE o.agent = b.agent AND o.ended_at IS NULL)
), firsts AS (
  SELECT DISTINCT ON (agent) change_id, agent, sr_id, started_at, session_id, harness, v
  FROM lost ORDER BY agent, started_at, sr_id
), parsed AS (
  SELECT f.change_id, f.agent, f.sr_id, f.session_id, f.started_at,
    'cc-' || f.session_id || '-main' AS token,
    f.v->>'description' AS descr,
    substring(f.v->>'description' from '^(panel-[0-9]+-[a-z][a-z0-9+-]*)') AS key,
    substring(f.v->>'description' from '^panel-([0-9]+)-')::int AS round,
    substring(f.v->>'description' from '^panel-[0-9]+-([a-z][a-z0-9+-]*)') AS slot,
    NULLIF(COALESCE(substring(f.v->>'description' from '\mrequest ([0-9]+)\M'),
      substring(f.v->>'description' from '\(r([0-9]+)\)'))::int, 0) AS request,
    COALESCE(f.v->>'model', f.v->>'modelVersion') AS model,
    COALESCE(substring(f.v->>'agent_type' from '^flow-(low|medium|high|xhigh|max)$'),
      (SELECT min(k) FROM jsonb_object_keys(
        CASE WHEN jsonb_typeof(f.v->'signals'->'served_efforts') = 'object' THEN f.v->'signals'->'served_efforts' ELSE '{}'::jsonb END) k
       HAVING count(*) = 1)) AS effort
  FROM firsts f
  WHERE f.harness = 'claude-code' AND f.session_id IS NOT NULL
    AND f.v->>'description' ~ '^panel-[0-9]+-[a-z]'
), roled AS (
  SELECT p.*,
    CASE
      WHEN descr ~ '\m(re-review|re-run|rerun)\M' THEN 'panel-rerun'
      WHEN descr ~ '\mreview\M' THEN 'panel-reviewer'
      WHEN started_at >= '2026-12-03 11:19:12+00' THEN CASE WHEN round = 1 THEN 'panel-reviewer' ELSE 'panel-rerun' END
    END AS role
  FROM parsed p
  WHERE slot !~ '(mutation|fix|merger)' AND model IS NOT NULL AND effort IS NOT NULL
), numbered AS (
  SELECT r.*,
    (SELECT COALESCE(max(d.seq), 0) FROM dispatches d WHERE d.change_id = r.change_id)
      + row_number() OVER (PARTITION BY r.change_id ORDER BY r.started_at, r.agent) AS seq,
    row_number() OVER (PARTITION BY r.change_id, r.token, r.key, COALESCE(r.request, 0) ORDER BY r.started_at, r.agent) AS key_rank
  FROM roled r
  WHERE r.role IS NOT NULL
)
INSERT INTO dispatches (
  change_id, stage_run_id, seq, role, slot, model, outcome, session_token, started_at, ended_at,
  time_split, metrics, notes, agent_id, dispatch_key, effort, session_id, request, policy_role
)
SELECT n.change_id, n.sr_id, n.seq, n.role, canonical_slot(n.slot), n.model, 'completed', n.token,
  n.started_at, n.started_at, 'null'::jsonb, '{}'::jsonb,
  'backfilled by 0138 from stage run metrics.dispatches: ' || n.descr,
  n.agent,
  CASE WHEN n.key_rank = 1 AND NOT EXISTS (
         SELECT 1 FROM dispatches d
         WHERE d.change_id = n.change_id AND d.session_token = n.token AND d.dispatch_key = n.key
           AND d.request_key = COALESCE(n.request, 0))
       THEN n.key ELSE n.key || '-backfilled-' || n.seq END,
  n.effort, n.session_id, n.request, n.role
FROM numbered n;
