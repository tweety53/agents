-- Schema-only dump of the database the pre-squash 0001..0146 migrations built,
-- plus the hand-made archive_guard_runs_20261120 table a live database holds
-- (input to the squash-cleanup.sql test).
SET LOCAL check_function_bodies = false;

CREATE FUNCTION canonical_severity(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT
    AS $$
  SELECT CASE lower(btrim(raw))
    WHEN 'critical' THEN 'critical'
    WHEN 'blocking' THEN 'critical'
    WHEN 'severe' THEN 'critical'
    WHEN 'important' THEN 'important'
    WHEN 'major' THEN 'important'
    WHEN 'high' THEN 'important'
    WHEN 'medium' THEN 'important'
    WHEN 'moderate' THEN 'important'
    ELSE 'minor'
  END
$$;

CREATE FUNCTION canonical_slot(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT
    AS $_$
  SELECT CASE s
    WHEN 'codereviewlow' THEN 'code-review-low'
    WHEN 'codereview' THEN 'code-review-low'
    WHEN 'primary-primary' THEN 'primary'
    WHEN 'visual-verification' THEN 'visual-verify'
    WHEN 'visualverify' THEN 'visual-verify'
    WHEN 'panelfix' THEN 'panel-fix'
    ELSE s
  END
  FROM (
    SELECT btrim(
      regexp_replace(
        lower(regexp_replace(regexp_replace(raw, '^(agents|gymie)-', ''), ' [0-9a-f]{17}$', '')),
        '[^a-z0-9+]+', '-', 'g'),
      '-') AS s
  ) t
$_$;

CREATE FUNCTION dispatch_class(role text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
  SELECT CASE role
    WHEN 'panel-reviewer' THEN 'reviewer' WHEN 'panel-rerun' THEN 'reviewer'
    WHEN 'gated-reviewer' THEN 'reviewer' WHEN 'gated-re-reviewer' THEN 'reviewer'
    WHEN 'self-review-pass' THEN 'reviewer' WHEN 'loop-review-1' THEN 'reviewer'
    WHEN 'loop-review-r' THEN 'reviewer'
    WHEN 'self-review-review-1' THEN 'reviewer'
    WHEN 'self-review-review-r' THEN 'reviewer' WHEN 'pipeline-fix-review-1' THEN 'reviewer'
    WHEN 'pipeline-fix-review-r' THEN 'reviewer'
    WHEN 'panel-merger' THEN 'merger'
    WHEN 'fixer' THEN 'panel-fix' WHEN 'minor-fix' THEN 'panel-fix'
    WHEN 'operator-asked' THEN 'implementer' WHEN 'loop-fix' THEN 'implementer'
    WHEN 'self-review-fix' THEN 'implementer'
    WHEN 'pipeline-fix-fix' THEN 'implementer' WHEN 'no-progress-fixer' THEN 'implementer'
    WHEN 'planner-short' THEN 'planner' WHEN 'plan-designer' THEN 'planner' WHEN 'designer' THEN 'planner'
    WHEN 'loop-plan' THEN 'planner' WHEN 'self-review-plan' THEN 'planner'
    WHEN 'pipeline-fix-plan' THEN 'planner'
    ELSE role
  END
$$;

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

CREATE FUNCTION reset_parent_split() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.started_at IS DISTINCT FROM OLD.started_at OR NEW.ended_at IS DISTINCT FROM OLD.ended_at THEN
    NEW.parent_split := NULL;
  END IF;
  RETURN NEW;
END $$;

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

CREATE TABLE archive_flow_learning_topics (
    id bigint CONSTRAINT flow_learning_topics_id_not_null NOT NULL,
    topic text CONSTRAINT flow_learning_topics_topic_not_null NOT NULL,
    note text CONSTRAINT flow_learning_topics_note_not_null NOT NULL,
    change text CONSTRAINT flow_learning_topics_change_not_null NOT NULL,
    project_key text CONSTRAINT flow_learning_topics_project_key_not_null NOT NULL,
    created_at timestamp with time zone DEFAULT now() CONSTRAINT flow_learning_topics_created_at_not_null NOT NULL
);

CREATE TABLE archive_flow_settings (
    id boolean DEFAULT true CONSTRAINT flow_settings_id_not_null NOT NULL,
    reviewers jsonb CONSTRAINT flow_settings_reviewers_not_null NOT NULL,
    updated_at timestamp with time zone DEFAULT now() CONSTRAINT flow_settings_updated_at_not_null NOT NULL,
    learning boolean DEFAULT true CONSTRAINT flow_settings_learning_not_null NOT NULL,
    CONSTRAINT flow_settings_id_check CHECK (id)
);

CREATE TABLE archive_guard_runs (
    id bigint,
    project_key text,
    guard text,
    worktree text,
    exit_code integer,
    outcome text,
    duration_ms integer,
    recorded_at timestamp with time zone,
    reasons text[],
    headless_role text,
    headless_model text,
    headless_effort text,
    headless_cost_usd double precision,
    headless_ms integer,
    wait_ms integer,
    bootstrap_ms integer,
    change text
);

CREATE TABLE archive_guard_substitutions (
    id bigint,
    change_id bigint,
    guard text,
    shape text,
    substitution text,
    recorded_at timestamp with time zone
);

CREATE TABLE archive_guard_verdicts (
    id bigint,
    change_id bigint,
    guard text,
    worktree text,
    verdict text,
    recorded_at timestamp with time zone,
    false_positive boolean,
    false_positive_reason text,
    flagged_at timestamp with time zone
);

CREATE TABLE archive_incidents (
    id bigint,
    project_key text,
    change_id bigint,
    guard text,
    symptom text,
    recovery text,
    minutes_lost integer,
    occurred_at timestamp with time zone
);

CREATE TABLE change_files (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    path text NOT NULL,
    body text NOT NULL,
    saved_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT change_files_path_check CHECK ((path <> ''::text))
);

CREATE SEQUENCE change_files_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE change_files_id_seq OWNED BY change_files.id;

CREATE TABLE change_summaries (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    summary text NOT NULL
);

CREATE SEQUENCE change_summaries_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE change_summaries_id_seq OWNED BY change_summaries.id;

CREATE TABLE change_task_counts (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    total_tasks integer NOT NULL,
    observed_at timestamp with time zone DEFAULT now() NOT NULL,
    corrections integer,
    CONSTRAINT change_task_counts_total_tasks_check CHECK ((total_tasks > 0))
);

CREATE SEQUENCE change_task_counts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE change_task_counts_id_seq OWNED BY change_task_counts.id;

CREATE TABLE changes (
    id bigint NOT NULL,
    project_key text NOT NULL,
    name text NOT NULL,
    state text NOT NULL,
    branch text,
    worktrees jsonb DEFAULT '{}'::jsonb NOT NULL,
    artifact_url text,
    jira_issue text,
    planning_effort text,
    models jsonb,
    review_panel_roster text,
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

CREATE TABLE confidence_estimates (
    id bigint NOT NULL,
    project_key text NOT NULL,
    change text NOT NULL,
    stage text NOT NULL,
    task text,
    score integer NOT NULL,
    gaps text[] NOT NULL,
    tags text[] NOT NULL,
    disposition text,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    review_status text DEFAULT 'to-review'::text NOT NULL,
    review_reason text,
    CONSTRAINT confidence_estimates_check CHECK (((stage = 'plan'::text) = (disposition IS NOT NULL))),
    CONSTRAINT confidence_estimates_check1 CHECK (((stage = 'implement'::text) = (task IS NOT NULL))),
    CONSTRAINT confidence_estimates_disposition_check CHECK ((disposition = ANY (ARRAY['raised'::text, 'later'::text]))),
    CONSTRAINT confidence_estimates_review_status_check CHECK ((review_status = ANY (ARRAY['to-review'::text, 'approved'::text, 'declined'::text]))),
    CONSTRAINT confidence_estimates_score_check CHECK (((score >= 1) AND (score <= 100))),
    CONSTRAINT confidence_estimates_stage_check CHECK ((stage = ANY (ARRAY['plan'::text, 'implement'::text])))
);

CREATE SEQUENCE confidence_estimates_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE confidence_estimates_id_seq OWNED BY confidence_estimates.id;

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
    notes text,
    agent_id text,
    dispatch_key text,
    diff_base text,
    effort text DEFAULT 'default'::text NOT NULL,
    cause text,
    session_id text,
    round_base text,
    request integer,
    pair_pick text,
    retimed jsonb,
    policy_role text,
    cause_detail text,
    time_split jsonb,
    end_written_at timestamp with time zone,
    request_key integer GENERATED ALWAYS AS (COALESCE(request, 0)) STORED,
    CONSTRAINT dispatches_request_check CHECK ((request > 0))
);

CREATE SEQUENCE dispatches_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE dispatches_id_seq OWNED BY dispatches.id;

CREATE TABLE finding_patterns (
    id bigint NOT NULL,
    pattern text NOT NULL,
    change_id bigint NOT NULL,
    finding_ref text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE SEQUENCE finding_patterns_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE finding_patterns_id_seq OWNED BY finding_patterns.id;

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
    regression_of text,
    deferral_category text,
    task_id text,
    CONSTRAINT findings_regression_of_not_self CHECK (((regression_of IS NULL) OR (regression_of <> ref))),
    CONSTRAINT findings_supersedes_not_self CHECK (((supersedes IS NULL) OR (supersedes <> ref)))
);

CREATE SEQUENCE findings_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE findings_id_seq OWNED BY findings.id;

CREATE SEQUENCE flow_learning_topics_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE flow_learning_topics_id_seq OWNED BY archive_flow_learning_topics.id;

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
    wait_ms integer DEFAULT 0 NOT NULL,
    bootstrap_ms integer,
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

CREATE TABLE guard_substitutions (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    guard text NOT NULL,
    shape text NOT NULL,
    substitution text NOT NULL,
    recorded_at timestamp with time zone NOT NULL,
    CONSTRAINT guard_substitutions_shape_check CHECK ((shape = ANY (ARRAY['single-repo'::text, 'cross-repo'::text])))
);

CREATE SEQUENCE guard_substitutions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE guard_substitutions_id_seq OWNED BY guard_substitutions.id;

CREATE TABLE guard_verdicts (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    guard text NOT NULL,
    worktree text NOT NULL,
    verdict text NOT NULL,
    recorded_at timestamp with time zone NOT NULL,
    false_positive boolean DEFAULT false NOT NULL,
    false_positive_reason text,
    flagged_at timestamp with time zone
);

CREATE SEQUENCE guard_verdicts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE guard_verdicts_id_seq OWNED BY guard_verdicts.id;

CREATE TABLE harvest_backfills (
    name text NOT NULL,
    ran_at timestamp with time zone NOT NULL
);

CREATE TABLE harvest_offsets (
    transcript_path text NOT NULL,
    byte_offset bigint NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    last_record_at timestamp with time zone
);

CREATE TABLE hazards (
    id bigint NOT NULL,
    project_key text NOT NULL,
    name text NOT NULL,
    body text NOT NULL,
    applies text NOT NULL,
    active boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT hazards_applies_check CHECK ((applies = ANY (ARRAY['all'::text, 'cross-repo'::text, 'single-repo'::text])))
);

CREATE SEQUENCE hazards_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE hazards_id_seq OWNED BY hazards.id;

CREATE TABLE incidents (
    id bigint NOT NULL,
    project_key text NOT NULL,
    change_id bigint,
    guard text NOT NULL,
    symptom text NOT NULL,
    recovery text NOT NULL,
    minutes_lost integer NOT NULL,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT incidents_minutes_lost_check CHECK ((minutes_lost >= 0))
);

CREATE SEQUENCE incidents_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE incidents_id_seq OWNED BY incidents.id;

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

CREATE TABLE panel_mutations (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    round integer DEFAULT 0 NOT NULL,
    path text NOT NULL,
    mutated text NOT NULL,
    test text NOT NULL
);

CREATE SEQUENCE panel_mutations_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE panel_mutations_id_seq OWNED BY panel_mutations.id;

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

CREATE TABLE policy_grants (
    change text NOT NULL,
    role text NOT NULL,
    granted_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT policy_grants_change_check CHECK ((change <> ''::text)),
    CONSTRAINT policy_grants_role_check CHECK ((role <> ''::text))
);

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
    main_checkout_path text NOT NULL,
    first_seen timestamp with time zone DEFAULT now() NOT NULL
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

CREATE TABLE schema_migrations (
    filename text NOT NULL,
    applied_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE self_review_findings (
    id bigint NOT NULL,
    project_key text NOT NULL,
    change text NOT NULL,
    angle text NOT NULL,
    note text NOT NULL,
    disposition text NOT NULL,
    ref text,
    blast_radius integer,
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

CREATE TABLE session_activity (
    session_id text NOT NULL,
    state text NOT NULL,
    detail text DEFAULT ''::text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_activity_state_check CHECK ((state = ANY (ARRAY['working'::text, 'question'::text, 'permission'::text, 'idle'::text, 'ended'::text])))
);

CREATE TABLE session_token_giveups (
    session_token text NOT NULL,
    reason text NOT NULL,
    gave_up_at timestamp with time zone NOT NULL,
    retries integer DEFAULT 0 NOT NULL
);

CREATE TABLE skill_loads (
    id bigint NOT NULL,
    path text NOT NULL,
    session_id text DEFAULT ''::text NOT NULL,
    loaded_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT skill_loads_path_check CHECK ((path <> ''::text))
);

CREATE SEQUENCE skill_loads_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE skill_loads_id_seq OWNED BY skill_loads.id;

CREATE TABLE spec_lastruns (
    project_key text NOT NULL,
    spec text NOT NULL,
    last_ran_at timestamp with time zone DEFAULT now() NOT NULL
);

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
    project_key text,
    jira_key text,
    auto_opened boolean DEFAULT false NOT NULL,
    request_n integer,
    transcript_path text,
    time_split jsonb,
    parent_split jsonb,
    CONSTRAINT stage_runs_owner_check CHECK (((change_id IS NOT NULL) OR ((project_key IS NOT NULL) AND (jira_key IS NOT NULL))))
);

CREATE SEQUENCE stage_runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE stage_runs_id_seq OWNED BY stage_runs.id;

CREATE TABLE suite_run_tests (
    suite_run_id bigint NOT NULL,
    package text NOT NULL,
    test text NOT NULL,
    cost_ms bigint NOT NULL,
    CONSTRAINT suite_run_tests_cost_ms_check CHECK ((cost_ms >= 0))
);

CREATE TABLE suite_runs (
    id bigint NOT NULL,
    project_key text NOT NULL,
    suite text NOT NULL,
    host text NOT NULL,
    duration_ms bigint NOT NULL,
    exit_code integer NOT NULL,
    ran_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT suite_runs_duration_ms_check CHECK ((duration_ms >= 0))
);

CREATE SEQUENCE suite_runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE suite_runs_id_seq OWNED BY suite_runs.id;

CREATE TABLE verify_runs (
    id bigint NOT NULL,
    change_id bigint NOT NULL,
    kind text NOT NULL,
    label text NOT NULL,
    seconds integer NOT NULL,
    tests integer NOT NULL,
    failed integer NOT NULL,
    exit_code integer NOT NULL,
    recorded_at timestamp with time zone NOT NULL,
    flaky integer,
    CONSTRAINT verify_runs_flaky_check CHECK ((flaky >= 0)),
    CONSTRAINT verify_runs_kind_check CHECK ((kind = ANY (ARRAY['run-verify-list'::text, 'recapture'::text])))
);

CREATE SEQUENCE verify_runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE verify_runs_id_seq OWNED BY verify_runs.id;

ALTER TABLE ONLY archive_flow_learning_topics ALTER COLUMN id SET DEFAULT nextval('flow_learning_topics_id_seq'::regclass);

ALTER TABLE ONLY change_files ALTER COLUMN id SET DEFAULT nextval('change_files_id_seq'::regclass);

ALTER TABLE ONLY change_summaries ALTER COLUMN id SET DEFAULT nextval('change_summaries_id_seq'::regclass);

ALTER TABLE ONLY change_task_counts ALTER COLUMN id SET DEFAULT nextval('change_task_counts_id_seq'::regclass);

ALTER TABLE ONLY changes ALTER COLUMN id SET DEFAULT nextval('changes_id_seq'::regclass);

ALTER TABLE ONLY confidence_estimates ALTER COLUMN id SET DEFAULT nextval('confidence_estimates_id_seq'::regclass);

ALTER TABLE ONLY decisions ALTER COLUMN id SET DEFAULT nextval('decisions_id_seq'::regclass);

ALTER TABLE ONLY dispatches ALTER COLUMN id SET DEFAULT nextval('dispatches_id_seq'::regclass);

ALTER TABLE ONLY finding_patterns ALTER COLUMN id SET DEFAULT nextval('finding_patterns_id_seq'::regclass);

ALTER TABLE ONLY findings ALTER COLUMN id SET DEFAULT nextval('findings_id_seq'::regclass);

ALTER TABLE ONLY guard_runs ALTER COLUMN id SET DEFAULT nextval('guard_runs_id_seq'::regclass);

ALTER TABLE ONLY guard_substitutions ALTER COLUMN id SET DEFAULT nextval('guard_substitutions_id_seq'::regclass);

ALTER TABLE ONLY guard_verdicts ALTER COLUMN id SET DEFAULT nextval('guard_verdicts_id_seq'::regclass);

ALTER TABLE ONLY hazards ALTER COLUMN id SET DEFAULT nextval('hazards_id_seq'::regclass);

ALTER TABLE ONLY incidents ALTER COLUMN id SET DEFAULT nextval('incidents_id_seq'::regclass);

ALTER TABLE ONLY older_issues ALTER COLUMN id SET DEFAULT nextval('older_issues_id_seq'::regclass);

ALTER TABLE ONLY panel_mutations ALTER COLUMN id SET DEFAULT nextval('panel_mutations_id_seq'::regclass);

ALTER TABLE ONLY panel_passes ALTER COLUMN id SET DEFAULT nextval('panel_passes_id_seq'::regclass);

ALTER TABLE ONLY requests ALTER COLUMN id SET DEFAULT nextval('requests_id_seq'::regclass);

ALTER TABLE ONLY self_review_findings ALTER COLUMN id SET DEFAULT nextval('self_review_findings_id_seq'::regclass);

ALTER TABLE ONLY skill_loads ALTER COLUMN id SET DEFAULT nextval('skill_loads_id_seq'::regclass);

ALTER TABLE ONLY stage_runs ALTER COLUMN id SET DEFAULT nextval('stage_runs_id_seq'::regclass);

ALTER TABLE ONLY suite_runs ALTER COLUMN id SET DEFAULT nextval('suite_runs_id_seq'::regclass);

ALTER TABLE ONLY verify_runs ALTER COLUMN id SET DEFAULT nextval('verify_runs_id_seq'::regclass);

ALTER TABLE ONLY change_files
    ADD CONSTRAINT change_files_change_id_path_key UNIQUE (change_id, path);

ALTER TABLE ONLY change_files
    ADD CONSTRAINT change_files_pkey PRIMARY KEY (id);

ALTER TABLE ONLY change_summaries
    ADD CONSTRAINT change_summaries_change_key UNIQUE (change_id);

ALTER TABLE ONLY change_summaries
    ADD CONSTRAINT change_summaries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY change_task_counts
    ADD CONSTRAINT change_task_counts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_project_key_name_key UNIQUE (project_key, name);

ALTER TABLE ONLY confidence_estimates
    ADD CONSTRAINT confidence_estimates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_session_key UNIQUE (change_id, session_token);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_key_key UNIQUE (change_id, session_token, dispatch_key, request_key);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_pkey PRIMARY KEY (id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_seq_key UNIQUE (change_id, seq);

ALTER TABLE ONLY finding_patterns
    ADD CONSTRAINT finding_patterns_occurrence_key UNIQUE (change_id, finding_ref);

ALTER TABLE ONLY finding_patterns
    ADD CONSTRAINT finding_patterns_pkey PRIMARY KEY (id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_ref_key UNIQUE (change_id, ref);

ALTER TABLE ONLY archive_flow_learning_topics
    ADD CONSTRAINT flow_learning_topics_pkey PRIMARY KEY (id);

ALTER TABLE ONLY archive_flow_settings
    ADD CONSTRAINT flow_settings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY guard_runs
    ADD CONSTRAINT guard_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY guard_substitutions
    ADD CONSTRAINT guard_substitutions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY guard_verdicts
    ADD CONSTRAINT guard_verdicts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_backfills
    ADD CONSTRAINT harvest_backfills_pkey PRIMARY KEY (name);

ALTER TABLE ONLY harvest_offsets
    ADD CONSTRAINT harvest_offsets_pkey PRIMARY KEY (transcript_path);

ALTER TABLE ONLY hazards
    ADD CONSTRAINT hazards_pkey PRIMARY KEY (id);

ALTER TABLE ONLY hazards
    ADD CONSTRAINT hazards_project_key_name_key UNIQUE (project_key, name);

ALTER TABLE ONLY incidents
    ADD CONSTRAINT incidents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY older_issues
    ADD CONSTRAINT older_issues_pkey PRIMARY KEY (id);

ALTER TABLE ONLY panel_mutations
    ADD CONSTRAINT panel_mutations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY panel_passes
    ADD CONSTRAINT panel_passes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY policy_grants
    ADD CONSTRAINT policy_grants_pkey PRIMARY KEY (change, role);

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

ALTER TABLE ONLY schema_migrations
    ADD CONSTRAINT schema_migrations_pkey PRIMARY KEY (filename);

ALTER TABLE ONLY self_review_findings
    ADD CONSTRAINT self_review_findings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY session_activity
    ADD CONSTRAINT session_activity_pkey PRIMARY KEY (session_id);

ALTER TABLE ONLY session_token_giveups
    ADD CONSTRAINT session_token_giveups_pkey PRIMARY KEY (session_token);

ALTER TABLE ONLY skill_loads
    ADD CONSTRAINT skill_loads_pkey PRIMARY KEY (id);

ALTER TABLE ONLY spec_lastruns
    ADD CONSTRAINT spec_lastruns_pkey PRIMARY KEY (project_key, spec);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_attempt_key UNIQUE (change_id, command, stage, attempt);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY suite_run_tests
    ADD CONSTRAINT suite_run_tests_pkey PRIMARY KEY (suite_run_id, package, test);

ALTER TABLE ONLY suite_runs
    ADD CONSTRAINT suite_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY verify_runs
    ADD CONSTRAINT verify_runs_pkey PRIMARY KEY (id);

CREATE INDEX change_task_counts_change ON change_task_counts USING btree (change_id, observed_at);

CREATE INDEX changes_branch ON changes USING btree (branch);

CREATE INDEX changes_jira_issue ON changes USING btree (jira_issue);

CREATE INDEX changes_pr_url ON changes USING btree (pr_url);

CREATE INDEX changes_state ON changes USING btree (state);

CREATE INDEX changes_updated_at ON changes USING btree (updated_at);

CREATE INDEX confidence_estimates_tags ON confidence_estimates USING gin (tags);

CREATE INDEX decisions_change_id ON decisions USING btree (change_id);

CREATE INDEX decisions_decision_gin ON decisions USING gin (decision);

CREATE INDEX dispatches_change_id ON dispatches USING btree (change_id);

CREATE INDEX dispatches_metrics_gin ON dispatches USING gin (metrics);

CREATE INDEX dispatches_model ON dispatches USING btree (model);

CREATE INDEX dispatches_role ON dispatches USING btree (role);

CREATE INDEX dispatches_started_at ON dispatches USING btree (started_at);

CREATE INDEX dispatches_task_id ON dispatches USING btree (task_id);

CREATE INDEX dispatches_time_split_pending ON dispatches USING btree (id) WHERE ((time_split IS NULL) AND (ended_at IS NOT NULL) AND (agent_id IS NOT NULL) AND (agent_id <> 'inline'::text));

CREATE INDEX finding_patterns_pattern ON finding_patterns USING btree (pattern);

CREATE INDEX findings_change_id ON findings USING btree (change_id);

CREATE INDEX findings_dispatch_id ON findings USING btree (dispatch_id);

CREATE INDEX findings_severity ON findings USING btree (severity);

CREATE INDEX findings_slot ON findings USING btree (slot);

CREATE INDEX findings_status ON findings USING btree (status);

CREATE INDEX flow_learning_topics_topic ON archive_flow_learning_topics USING btree (topic);

CREATE INDEX guard_runs_change ON guard_runs USING btree (project_key, change) WHERE (change IS NOT NULL);

CREATE INDEX guard_runs_project_key ON guard_runs USING btree (project_key);

CREATE INDEX guard_runs_recorded_at ON guard_runs USING btree (recorded_at);

CREATE INDEX guard_substitutions_change_id ON guard_substitutions USING btree (change_id);

CREATE INDEX guard_verdicts_change_id ON guard_verdicts USING btree (change_id);

CREATE INDEX harvest_offsets_agent_id ON harvest_offsets USING btree ("substring"(transcript_path, '/agent-([0-9a-z]+)\.jsonl$'::text));

CREATE INDEX hazards_project_key ON hazards USING btree (project_key);

CREATE INDEX incidents_project_key ON incidents USING btree (project_key);

CREATE INDEX older_issues_change_id ON older_issues USING btree (change_id);

CREATE INDEX panel_mutations_change_id ON panel_mutations USING btree (change_id);

CREATE INDEX panel_passes_change_id ON panel_passes USING btree (change_id);

CREATE INDEX self_review_findings_files ON self_review_findings USING gin (files);

CREATE UNIQUE INDEX self_review_findings_once ON self_review_findings USING btree (project_key, change, angle, disposition, COALESCE(ref, ''::text), md5(note));

CREATE INDEX self_review_findings_project_change ON self_review_findings USING btree (project_key, change);

CREATE INDEX self_review_findings_theme ON self_review_findings USING btree (project_key, theme);

CREATE INDEX skill_loads_loaded_at ON skill_loads USING btree (loaded_at);

CREATE INDEX stage_runs_change_id ON stage_runs USING btree (change_id);

CREATE INDEX stage_runs_command ON stage_runs USING btree (command);

CREATE INDEX stage_runs_ended_at ON stage_runs USING btree (ended_at);

CREATE INDEX stage_runs_harness ON stage_runs USING btree (harness);

CREATE INDEX stage_runs_metrics_gin ON stage_runs USING gin (metrics);

CREATE INDEX stage_runs_open_session_token ON stage_runs USING btree (session_token) WHERE (ended_at IS NULL);

CREATE INDEX stage_runs_outcome ON stage_runs USING btree (outcome);

CREATE INDEX stage_runs_parent_split_pending ON stage_runs USING btree (id) WHERE ((parent_split IS NULL) AND (session_id IS NOT NULL) AND (ended_at IS NOT NULL));

CREATE UNIQUE INDEX stage_runs_plan_attempt_key ON stage_runs USING btree (project_key, jira_key, command, stage, attempt) WHERE (change_id IS NULL);

CREATE INDEX stage_runs_stage ON stage_runs USING btree (stage);

CREATE INDEX stage_runs_started_at ON stage_runs USING btree (started_at);

CREATE INDEX stage_runs_time_split_pending ON stage_runs USING btree (id) WHERE ((time_split IS NULL) AND (session_token ~~ 'cc-%'::text));

CREATE INDEX stage_runs_unattached_plan ON stage_runs USING btree (project_key, jira_key) WHERE (change_id IS NULL);

CREATE INDEX stage_runs_unresolved_session_token ON stage_runs USING btree (session_token) WHERE ((session_token IS NOT NULL) AND (session_id IS NULL));

CREATE INDEX suite_runs_project_suite ON suite_runs USING btree (project_key, suite, ran_at);

CREATE INDEX verify_runs_change_id ON verify_runs USING btree (change_id);

CREATE TRIGGER dispatches_reset_time_split BEFORE UPDATE OF started_at, ended_at ON dispatches FOR EACH ROW EXECUTE FUNCTION reset_time_split();

CREATE TRIGGER stage_runs_reset_parent_split BEFORE UPDATE OF started_at, ended_at ON stage_runs FOR EACH ROW EXECUTE FUNCTION reset_parent_split();

CREATE TRIGGER stage_runs_reset_time_split BEFORE UPDATE OF started_at, ended_at ON stage_runs FOR EACH ROW EXECUTE FUNCTION reset_time_split();

ALTER TABLE ONLY change_files
    ADD CONSTRAINT change_files_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY change_summaries
    ADD CONSTRAINT change_summaries_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY change_task_counts
    ADD CONSTRAINT change_task_counts_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY changes
    ADD CONSTRAINT changes_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY confidence_estimates
    ADD CONSTRAINT confidence_estimates_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY decisions
    ADD CONSTRAINT decisions_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY dispatches
    ADD CONSTRAINT dispatches_stage_run_id_fkey FOREIGN KEY (stage_run_id) REFERENCES stage_runs(id);

ALTER TABLE ONLY finding_patterns
    ADD CONSTRAINT finding_patterns_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_dispatch_id_fkey FOREIGN KEY (dispatch_id) REFERENCES dispatches(id);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_regression_of_fk FOREIGN KEY (change_id, regression_of) REFERENCES findings(change_id, ref);

ALTER TABLE ONLY findings
    ADD CONSTRAINT findings_supersedes_fk FOREIGN KEY (change_id, supersedes) REFERENCES findings(change_id, ref);

ALTER TABLE ONLY guard_runs
    ADD CONSTRAINT guard_runs_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY guard_substitutions
    ADD CONSTRAINT guard_substitutions_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY guard_verdicts
    ADD CONSTRAINT guard_verdicts_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY hazards
    ADD CONSTRAINT hazards_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY incidents
    ADD CONSTRAINT incidents_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY incidents
    ADD CONSTRAINT incidents_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY older_issues
    ADD CONSTRAINT older_issues_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY panel_mutations
    ADD CONSTRAINT panel_mutations_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY panel_passes
    ADD CONSTRAINT panel_passes_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY requests
    ADD CONSTRAINT requests_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY self_review_findings
    ADD CONSTRAINT self_review_findings_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY spec_lastruns
    ADD CONSTRAINT spec_lastruns_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);

ALTER TABLE ONLY stage_runs
    ADD CONSTRAINT stage_runs_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY suite_run_tests
    ADD CONSTRAINT suite_run_tests_suite_run_id_fkey FOREIGN KEY (suite_run_id) REFERENCES suite_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY suite_runs
    ADD CONSTRAINT suite_runs_project_key_fkey FOREIGN KEY (project_key) REFERENCES projects(project_key);

ALTER TABLE ONLY verify_runs
    ADD CONSTRAINT verify_runs_change_id_fkey FOREIGN KEY (change_id) REFERENCES changes(id);


CREATE TABLE archive_guard_runs_20261120 (
    id bigint,
    project_key text,
    guard text,
    worktree text,
    exit_code integer,
    outcome text,
    duration_ms integer,
    recorded_at timestamp with time zone,
    reasons text[],
    headless_role text,
    headless_model text,
    headless_effort text,
    headless_cost_usd double precision,
    headless_ms integer
);

CREATE TABLE change_repos (
    change_id bigint NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    repo_root text NOT NULL,
    merge_base text,
    PRIMARY KEY (change_id, repo_root)
);

CREATE INDEX change_repos_repo_root ON change_repos USING btree (repo_root);

ALTER TABLE stage_runs
    ADD CONSTRAINT stage_runs_repo_root_fk FOREIGN KEY (change_id, repo_root) REFERENCES change_repos(change_id, repo_root);

CREATE TABLE hook_runs (
    id bigserial PRIMARY KEY,
    hook text NOT NULL CHECK (hook <> ''),
    duration_us bigint NOT NULL CHECK (duration_us >= 0),
    ran_at timestamp with time zone NOT NULL
);

CREATE INDEX hook_runs_ran_at ON hook_runs USING btree (ran_at);
