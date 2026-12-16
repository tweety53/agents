-- 0001_schema.sql: the flow stats schema baseline.
--
-- Squashed from the old 0001..0147 migrations (schema-only pg_dump of their
-- result after stats/scripts/squash-cleanup.sql), plus the role_pairs seed
-- rows. A database built by the old migrations moves onto this baseline by
-- running that script once (runbook in its header and stats/README.md).

-- SQL function bodies name tables created further down.
SET LOCAL check_function_bodies = false;

CREATE FUNCTION dispatch_stage_run(p_change bigint, p_token text, p_at timestamp with time zone) RETURNS bigint
    LANGUAGE sql STABLE
    AS $$
  WITH candidates AS (
    SELECT id, session_token FROM stage_runs
    WHERE change_id = p_change AND started_at <= p_at AND (ended_at IS NULL OR p_at < ended_at)
  ), same_token AS (
    SELECT id FROM candidates WHERE session_token = p_token
  )
  SELECT CASE
    WHEN (SELECT COUNT(*) FROM same_token) = 1 THEN (SELECT id FROM same_token)
    WHEN (SELECT COUNT(*) FROM candidates) = 1 THEN (SELECT id FROM candidates)
  END
$$;

CREATE FUNCTION finding_dispatch(change bigint, rnd integer, slot text) RETURNS bigint
    LANGUAGE sql STABLE
    AS $_$
  SELECT CASE WHEN count(*) = 1 THEN min(d.id) END
  FROM dispatches d
  WHERE d.change_id = $1
    AND d.role IN ('panel-reviewer', 'panel-rerun')
    AND $3 = ANY (string_to_array(d.slot, '+'))
    AND d.dispatch_key LIKE 'panel-' || $2 || '-%'
    AND d.dispatch_key NOT LIKE '%-stopped-%'
$_$;

CREATE FUNCTION jsonb_deep_add(a jsonb, b jsonb) RETURNS jsonb
    LANGUAGE sql IMMUTABLE
    AS $$
  SELECT CASE
    WHEN jsonb_typeof(a) = 'object' AND jsonb_typeof(b) = 'object' THEN
      COALESCE(
        (SELECT jsonb_object_agg(
           key,
           CASE
             WHEN a -> key IS NULL THEN b -> key
             WHEN b -> key IS NULL THEN a -> key
             ELSE jsonb_deep_add(a -> key, b -> key)
           END
         )
         FROM (
           SELECT key FROM jsonb_object_keys(a) AS key
           UNION
           SELECT key FROM jsonb_object_keys(b) AS key
         ) all_keys),
        '{}'::jsonb
      )
    WHEN jsonb_typeof(a) = 'number' AND jsonb_typeof(b) = 'number' THEN
      to_jsonb((a #>> '{}')::numeric + (b #>> '{}')::numeric)
    ELSE b
  END
$$;

CREATE FUNCTION jsonb_deep_merge(a jsonb, b jsonb) RETURNS jsonb
    LANGUAGE sql IMMUTABLE
    AS $$
  SELECT CASE
    WHEN jsonb_typeof(a) = 'object' AND jsonb_typeof(b) = 'object' THEN
      COALESCE(
        (SELECT jsonb_object_agg(
           key,
           CASE
             WHEN a -> key IS NULL THEN b -> key
             WHEN b -> key IS NULL THEN a -> key
             ELSE jsonb_deep_merge(a -> key, b -> key)
           END
         )
         FROM (
           SELECT key FROM jsonb_object_keys(a) AS key
           UNION
           SELECT key FROM jsonb_object_keys(b) AS key
         ) all_keys),
        '{}'::jsonb
      )
    ELSE b
  END
$$;

CREATE FUNCTION model_family(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT
    AS $$
  SELECT CASE
    WHEN s LIKE '%opus%' THEN 'opus'
    WHEN s LIKE '%sonnet%' THEN 'sonnet'
    WHEN s LIKE '%haiku%' THEN 'haiku'
    WHEN s LIKE '%fable%' THEN 'fable'
    WHEN s LIKE '%glm%' THEN 'glm'
    ELSE s
  END
  FROM (SELECT lower(btrim(raw)) AS s) t
$$;

CREATE FUNCTION reset_time_split() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.started_at IS DISTINCT FROM OLD.started_at OR NEW.ended_at IS DISTINCT FROM OLD.ended_at THEN
    NEW.time_split := NULL;
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION state_rank(state text) RETURNS integer
    LANGUAGE sql IMMUTABLE
    AS $$
  SELECT CASE state
    WHEN 'STARTED' THEN 0
    WHEN 'IN_PROGRESS' THEN 1
    WHEN 'FINISHED' THEN 2
    ELSE -1
  END
$$;

CREATE TABLE change_files (
    change_id bigint NOT NULL,
    path text NOT NULL,
    body text NOT NULL,
    CONSTRAINT change_files_path_check CHECK ((path <> ''::text))
);

CREATE TABLE changes (
    id bigint NOT NULL,
    project_key text NOT NULL,
    name text NOT NULL,
    state text NOT NULL,
    branch text,
    worktrees jsonb DEFAULT '{}'::jsonb NOT NULL,
    jira_issue text,
    pr_url text,
    updated_at timestamp with time zone NOT NULL,
    updated_by text NOT NULL,
    withdrawn boolean DEFAULT false NOT NULL
);

CREATE SEQUENCE changes_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE changes_id_seq OWNED BY changes.id;

CREATE TABLE decisions (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    session_token text NOT NULL,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    decision jsonb NOT NULL
);

CREATE SEQUENCE decisions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE decisions_id_seq OWNED BY decisions.id;

CREATE TABLE dispatches (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    stage_run_id bigint,
    seq integer NOT NULL,
    task_id text,
    role text NOT NULL,
    slot text,
    model text NOT NULL,
    commit_sha text,
    outcome text,
    session_token text,
    started_at timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    metrics jsonb DEFAULT '{}'::jsonb NOT NULL,
    agent_id text,
    dispatch_key text,
    effort text DEFAULT 'default'::text NOT NULL,
    cause text,
    session_id text,
    request integer,
    retimed jsonb,
    time_split jsonb,
    CONSTRAINT dispatches_request_check CHECK ((request > 0))
);

CREATE SEQUENCE dispatches_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE dispatches_id_seq OWNED BY dispatches.id;

CREATE TABLE findings (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    dispatch_id bigint,
    ref text NOT NULL,
    round integer NOT NULL,
    slot text NOT NULL,
    severity text NOT NULL,
    location text,
    note text NOT NULL,
    status text NOT NULL,
    reproducer text,
    supersedes text,
    task_id text,
    CONSTRAINT findings_supersedes_not_self CHECK (((supersedes IS NULL) OR (supersedes <> ref)))
);

CREATE SEQUENCE findings_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE findings_id_seq OWNED BY findings.id;

CREATE TABLE guard_runs (
    id bigint NOT NULL,
    project_key text NOT NULL,
    guard text NOT NULL,
    worktree text NOT NULL,
    exit_code integer NOT NULL,
    outcome text NOT NULL,
    duration_ms integer NOT NULL,
    recorded_at timestamp with time zone NOT NULL,
    reasons text[],
    headless_role text,
    headless_model text,
    headless_effort text,
    headless_cost_usd double precision,
    headless_ms integer,
    change text,
    CONSTRAINT guard_runs_duration_ms_check CHECK ((duration_ms >= 0)),
    CONSTRAINT guard_runs_outcome_check CHECK ((outcome = ANY (ARRAY['clear'::text, 'fired'::text, 'cannot-answer'::text])))
);

CREATE SEQUENCE guard_runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE guard_runs_id_seq OWNED BY guard_runs.id;

CREATE TABLE harvest_offsets (
    transcript_path text NOT NULL,
    byte_offset bigint NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    last_record_at timestamp with time zone
);

CREATE TABLE older_issues (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    text text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    filed_in text DEFAULT ''::text NOT NULL
);

CREATE SEQUENCE older_issues_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE older_issues_id_seq OWNED BY older_issues.id;

CREATE TABLE panel_passes (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    round integer DEFAULT 0 NOT NULL,
    note text NOT NULL
);

CREATE SEQUENCE panel_passes_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE panel_passes_id_seq OWNED BY panel_passes.id;

CREATE TABLE pricing (
    model text NOT NULL,
    effective_from timestamp with time zone NOT NULL,
    input_per_mtok numeric NOT NULL,
    output_per_mtok numeric NOT NULL,
    cache_read_per_mtok numeric NOT NULL,
    cache_write_5m_per_mtok numeric NOT NULL,
    cache_write_1h_per_mtok numeric,
    fast_input_per_mtok numeric,
    fast_output_per_mtok numeric
);

CREATE TABLE projects (
    project_key text NOT NULL,
    main_checkout_path text NOT NULL
);

CREATE TABLE quota_snapshots (
    taken_at timestamp with time zone NOT NULL,
    pct double precision NOT NULL,
    CONSTRAINT quota_snapshots_pct_check CHECK (((pct >= (0)::double precision) AND (pct <= (100)::double precision)))
);

CREATE TABLE requests (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    n integer NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    brainstorm_reason text DEFAULT ''::text NOT NULL,
    received_at timestamp with time zone DEFAULT now() NOT NULL,
    ended_at timestamp with time zone,
    outcome text,
    commit_sha text,
    base_sha text,
    reason text DEFAULT ''::text NOT NULL,
    CONSTRAINT requests_check CHECK (((ended_at IS NULL) = (outcome IS NULL))),
    CONSTRAINT requests_n_check CHECK ((n > 0)),
    CONSTRAINT requests_outcome_check CHECK ((outcome = ANY (ARRAY['landed'::text, 'answered'::text, 'dropped'::text])))
);

CREATE SEQUENCE requests_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE requests_id_seq OWNED BY requests.id;

CREATE TABLE role_pairs (
    role text NOT NULL,
    tier text NOT NULL,
    pair text NOT NULL,
    "position" integer NOT NULL,
    CONSTRAINT role_pairs_pair_check CHECK ((pair ~ '^[a-z][a-z0-9.-]*/[A-Za-z][A-Za-z0-9._-]*(@[a-z]+)?$'::text)),
    CONSTRAINT role_pairs_position_check CHECK (("position" >= 0)),
    CONSTRAINT role_pairs_role_check CHECK ((role ~ '^[a-z][a-z0-9-]*$'::text)),
    CONSTRAINT role_pairs_tier_check CHECK ((tier = ANY (ARRAY['base'::text, 'optin'::text])))
);

CREATE TABLE self_review_findings (
    id bigint NOT NULL,
    project_key text NOT NULL,
    change text NOT NULL,
    angle text NOT NULL,
    note text NOT NULL,
    disposition text NOT NULL,
    ref text,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    severity text,
    detail text,
    review_status text,
    review_reason text,
    theme text GENERATED ALWAYS AS ("substring"(note, '^\[theme: ([a-z0-9-]+)\]'::text)) STORED,
    effort text GENERATED ALWAYS AS ("substring"(detail, '(?m)^Effort: ([A-Za-z]+)'::text)) STORED,
    kind text,
    impact text,
    evidence text,
    root_cause text,
    proposal text,
    files text[],
    CONSTRAINT self_review_findings_disposition_check CHECK ((disposition = ANY (ARRAY['fixed'::text, 'filed'::text, 'declined'::text, 'noted'::text, 'suggested'::text]))),
    CONSTRAINT self_review_findings_kind_check CHECK ((kind = ANY (ARRAY['fix'::text, 'cut'::text, 'simplify'::text]))),
    CONSTRAINT self_review_findings_review_status_check CHECK ((review_status = ANY (ARRAY['to-review'::text, 'approved'::text, 'declined'::text]))),
    CONSTRAINT self_review_findings_severity_check CHECK ((severity = ANY (ARRAY['critical'::text, 'important'::text, 'minor'::text]))),
    CONSTRAINT self_review_findings_status_matches_disposition CHECK (((disposition = 'suggested'::text) = (review_status IS NOT NULL)))
);

CREATE SEQUENCE self_review_findings_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE self_review_findings_id_seq OWNED BY self_review_findings.id;

CREATE TABLE stage_runs (
    id bigint NOT NULL,
    change_id bigint,
    repo_root text,
    harness text NOT NULL,
    session_id text,
    command text NOT NULL,
    stage text NOT NULL,
    attempt integer NOT NULL,
    started_at timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    outcome text,
    metrics jsonb DEFAULT '{}'::jsonb NOT NULL,
    session_token text,
    auto_opened boolean DEFAULT false NOT NULL,
    request_n integer,
    transcript_path text,
    time_split jsonb
);

CREATE SEQUENCE stage_runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE stage_runs_id_seq OWNED BY stage_runs.id;

ALTER TABLE ONLY changes ALTER COLUMN id SET DEFAULT nextval('changes_id_seq'::regclass);

ALTER TABLE ONLY decisions ALTER COLUMN id SET DEFAULT nextval('decisions_id_seq'::regclass);

ALTER TABLE ONLY dispatches ALTER COLUMN id SET DEFAULT nextval('dispatches_id_seq'::regclass);

ALTER TABLE ONLY findings ALTER COLUMN id SET DEFAULT nextval('findings_id_seq'::regclass);

ALTER TABLE ONLY guard_runs ALTER COLUMN id SET DEFAULT nextval('guard_runs_id_seq'::regclass);

ALTER TABLE ONLY older_issues ALTER COLUMN id SET DEFAULT nextval('older_issues_id_seq'::regclass);

ALTER TABLE ONLY panel_passes ALTER COLUMN id SET DEFAULT nextval('panel_passes_id_seq'::regclass);

ALTER TABLE ONLY requests ALTER COLUMN id SET DEFAULT nextval('requests_id_seq'::regclass);

ALTER TABLE ONLY self_review_findings ALTER COLUMN id SET DEFAULT nextval('self_review_findings_id_seq'::regclass);

ALTER TABLE ONLY stage_runs ALTER COLUMN id SET DEFAULT nextval('stage_runs_id_seq'::regclass);

ALTER TABLE ONLY change_files
    ADD CONSTRAINT change_files_change_id_path_key UNIQUE (change_id, path);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_project_key_name_key UNIQUE (project_key, name);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_session_key UNIQUE (change_id, session_token);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_key_key UNIQUE NULLS NOT DISTINCT (change_id, session_token, dispatch_key, request);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_pkey PRIMARY KEY (id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_seq_key UNIQUE (change_id, seq);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_ref_key UNIQUE (change_id, ref);

ALTER TABLE ONLY guard_runs
    ADD CONSTRAINT guard_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_offsets
    ADD CONSTRAINT harvest_offsets_pkey PRIMARY KEY (transcript_path);

ALTER TABLE ONLY older_issues
    ADD CONSTRAINT older_issues_pkey PRIMARY KEY (id);

ALTER TABLE ONLY panel_passes
    ADD CONSTRAINT panel_passes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pricing
    ADD CONSTRAINT pricing_pkey PRIMARY KEY (model, effective_from);

ALTER TABLE ONLY projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (project_key);

ALTER TABLE ONLY quota_snapshots
    ADD CONSTRAINT quota_snapshots_pkey PRIMARY KEY (taken_at);

ALTER TABLE ONLY requests
    ADD CONSTRAINT requests_change_id_n_key UNIQUE (change_id, n);

ALTER TABLE ONLY requests
    ADD CONSTRAINT requests_pkey PRIMARY KEY (id);

ALTER TABLE ONLY role_pairs
    ADD CONSTRAINT role_pairs_pkey PRIMARY KEY (role, tier, pair);

ALTER TABLE ONLY self_review_findings
    ADD CONSTRAINT self_review_findings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_attempt_key UNIQUE (change_id, command, stage, attempt);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_pkey PRIMARY KEY (id);

CREATE INDEX changes_branch ON changes USING btree (branch);

CREATE INDEX changes_jira_issue ON changes USING btree (jira_issue);

CREATE INDEX changes_pr_url ON changes USING btree (pr_url);

CREATE INDEX changes_state ON changes USING btree (state);

CREATE INDEX changes_updated_at ON changes USING btree (updated_at);

CREATE INDEX decisions_change_id ON decisions USING btree (change_id);

CREATE INDEX decisions_decision_gin ON decisions USING gin (decision);

CREATE INDEX dispatches_change_id ON dispatches USING btree (change_id);

CREATE INDEX dispatches_metrics_gin ON dispatches USING gin (metrics);

CREATE INDEX dispatches_model ON dispatches USING btree (model);

CREATE INDEX dispatches_role ON dispatches USING btree (role);

CREATE INDEX dispatches_started_at ON dispatches USING btree (started_at);

CREATE INDEX dispatches_task_id ON dispatches USING btree (task_id);

CREATE INDEX findings_change_id ON findings USING btree (change_id);

CREATE INDEX findings_dispatch_id ON findings USING btree (dispatch_id);

CREATE INDEX findings_severity ON findings USING btree (severity);

CREATE INDEX findings_slot ON findings USING btree (slot);

CREATE INDEX findings_status ON findings USING btree (status);

CREATE INDEX guard_runs_change ON guard_runs USING btree (project_key, change) WHERE (change IS NOT NULL);

CREATE INDEX guard_runs_project_key ON guard_runs USING btree (project_key);

CREATE INDEX guard_runs_recorded_at ON guard_runs USING btree (recorded_at);

CREATE INDEX harvest_offsets_agent_id ON harvest_offsets USING btree ("substring"(transcript_path, '/agent-([0-9a-z]+)\.jsonl$'::text));

CREATE INDEX older_issues_change_id ON older_issues USING btree (change_id);

CREATE INDEX panel_passes_change_id ON panel_passes USING btree (change_id);

CREATE INDEX self_review_findings_files ON self_review_findings USING gin (files);

CREATE UNIQUE INDEX self_review_findings_once ON self_review_findings USING btree (project_key, change, angle, disposition, COALESCE(ref, ''::text), md5(note));

CREATE INDEX self_review_findings_project_change ON self_review_findings USING btree (project_key, change);

CREATE INDEX self_review_findings_theme ON self_review_findings USING btree (project_key, theme);

CREATE INDEX stage_runs_change_id ON stage_runs USING btree (change_id);

CREATE INDEX stage_runs_command ON stage_runs USING btree (command);

CREATE INDEX stage_runs_ended_at ON stage_runs USING btree (ended_at);

CREATE INDEX stage_runs_harness ON stage_runs USING btree (harness);

CREATE INDEX stage_runs_metrics_gin ON stage_runs USING gin (metrics);

CREATE INDEX stage_runs_open_session_token ON stage_runs USING btree (session_token) WHERE (ended_at IS NULL);

CREATE INDEX stage_runs_outcome ON stage_runs USING btree (outcome);

CREATE INDEX stage_runs_stage ON stage_runs USING btree (stage);

CREATE INDEX stage_runs_started_at ON stage_runs USING btree (started_at);

CREATE TRIGGER dispatches_reset_time_split BEFORE UPDATE OF started_at, ended_at ON dispatches FOR EACH ROW EXECUTE FUNCTION reset_time_split();

CREATE TRIGGER stage_runs_reset_time_split BEFORE UPDATE OF started_at, ended_at ON stage_runs FOR EACH ROW EXECUTE FUNCTION reset_time_split();

ALTER TABLE ONLY change_files
    ADD CONSTRAINT change_files_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_stage_run_id_fkey FOREIGN KEY (stage_run_id) REFERENCES stage_runs(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_dispatch_id_fkey FOREIGN KEY (dispatch_id) REFERENCES dispatches(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_supersedes_fk FOREIGN KEY (change_id, supersedes) REFERENCES findings(change_id, ref);

ALTER TABLE ONLY guard_runs
    ADD CONSTRAINT guard_runs_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY older_issues
    ADD CONSTRAINT older_issues_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY panel_passes
    ADD CONSTRAINT panel_passes_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY requests
    ADD CONSTRAINT requests_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY self_review_findings
    ADD CONSTRAINT self_review_findings_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

INSERT INTO role_pairs VALUES
	('explorer', 'base', 'opus/Explore@low', 0),
	('explorer', 'base', 'opus/Explore@medium', 1),
	('implementer', 'base', 'sonnet/flow-medium', 3),
	('operator-asked', 'base', 'opus/flow-medium', 0),
	('operator-asked', 'base', 'opus/flow-high', 1),
	('operator-asked', 'base', 'sonnet/flow-medium', 2),
	('panel-reviewer', 'base', 'opus/flow-low', 0),
	('panel-reviewer', 'base', 'opus/flow-medium', 1),
	('panel-reviewer', 'base', 'fable/flow-low', 2),
	('panel-reviewer', 'base', 'fable/flow-medium', 3),
	('panel-rerun', 'base', 'opus/flow-low', 0),
	('panel-rerun', 'base', 'sonnet/flow-low', 1),
	('visual-verifier', 'base', 'opus/flow-low', 0),
	('self-review-pass', 'base', 'opus/flow-medium', 0),
	('pair-judge', 'base', 'sonnet/flow-low', 0),
	('decider', 'base', 'opus/flow-low', 0),
	('general', 'base', 'sonnet/flow-low', 0),
	('designer', 'base', 'opus/flow-medium', 0),
	('designer', 'base', 'opus/flow-low', 1),
	('designer', 'base', 'opus/flow-high', 2),
	('designer', 'optin', 'fable/flow-xhigh', 0),
	('designer', 'optin', 'fable/flow-high', 1),
	('designer', 'optin', 'fable/flow-medium', 2),
	('planner', 'base', 'opus/flow-planner@medium', 0),
	('planner', 'base', 'opus/flow-planner@low', 1),
	('planner', 'base', 'opus/flow-planner@high', 2),
	('planner', 'base', 'opus/flow-planner@xhigh', 3),
	('planner', 'base', 'fable/flow-planner@xhigh', 4),
	('planner', 'base', 'fable/flow-planner@high', 5),
	('planner', 'base', 'fable/flow-planner@medium', 6),
	('fixer', 'base', 'sonnet/flow-medium', 3),
	('fixer', 'base', 'sonnet/flow-low', 0),
	('fixer', 'base', 'opus/flow-low', 1),
	('fixer', 'base', 'opus/flow-medium', 2),
	('implementer', 'base', 'sonnet/flow-low', 0),
	('implementer', 'base', 'opus/flow-low', 1),
	('implementer', 'base', 'opus/flow-medium', 2);

