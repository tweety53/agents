-- 0137_dispatch_key_per_request.sql: a dispatch key names one row per
-- /flow-interactive request, not one per session.
-- request_key is generated: a data-only restore must omit it (pg_dump does).
--
-- An interactive session numbers review rounds per request, so every
-- request's first review is panel-1-primary under the coordinator's one
-- session token, and an executor's operator-<k> can be sent again for a
-- later request. Keyed on (change, token, key) alone, the later request's
-- begin reopened and rewrote the earlier request's closed row (and a begin
-- while it was open recorded nothing), so each such dispatch but the
-- latest lost its row and read as an unrecorded agent.
--
-- The request joins the key through request_key, the request or 0 for
-- none: a /flow run's rows carry no request and stay deduplicated exactly
-- as before, while a row with no token or key still conflicts with
-- nothing (0012).

ALTER TABLE dispatches
  ADD COLUMN request_key INTEGER GENERATED ALWAYS AS (COALESCE(request, 0)) STORED;

ALTER TABLE dispatches DROP CONSTRAINT dispatches_key_key;

ALTER TABLE dispatches
  ADD CONSTRAINT dispatches_key_key UNIQUE (change_id, session_token, dispatch_key, request_key);
