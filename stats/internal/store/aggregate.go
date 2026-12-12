package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/stages"
)

// Period bounds an aggregation by a stage run's start instant:
// [From, To). A stage run that starts before the period and ends inside it
// is attributed to whichever period contains its start -- never the one
// that contains its end -- and every aggregation method below applies that
// same convention, so a run is never double-counted across two adjacent
// periods and never silently dropped from both.
type Period struct {
	From time.Time
	To   time.Time
}

// LiveStateRow is one row of the live state board: one change, its current
// state, and when it was last updated. PlannedTasks and CurrentTasks are
// the change's first and latest change_task_counts observations (KAN-415)
// -- nil together when the change was never observed, which is the board's
// absence-is-never-zero case: no observation reads as no figure, never as
// a count of zero.
//
// RunCount, CostUsd, WallClockMs and Errors total the change's runs over
// its whole life, never bounded by the board's period (design.md's
// board-run-totals): a run is the stage rows sharing a session token, a
// token-less stage row is a run of its own; a run's wall clock spans its
// first start to its last end, and is 0 while any of its stages is open;
// cost sums each row's numeric cost_usd; errors sum tool and API errors
// from both the main and sidechain signals.
type LiveStateRow struct {
	ProjectKey string
	Name       string
	State      State
	UpdatedAt  time.Time
	UpdatedBy  string

	PlannedTasks *int
	CurrentTasks *int

	RunCount    int
	CostUsd     float64
	WallClockMs int64

	// Cost24h, Cost7d and Cost30d sum only the stage runs started within
	// that window of now, so a period total never counts older spend.
	Cost24h, Cost7d, Cost30d float64
	Errors                   int

	// CurrentStage and CurrentStageStartedAt are the change's latest open
	// stage run; DoneTasks counts the distinct tasks an implementer
	// dispatch committed, nil when the change has no implementer dispatch;
	// Activity, ActivityDetail and ActivitySince are the session activity of
	// the open run, or of the latest run between stages, when its session
	// activity (store.SetSessionActivity). Each is nil when absent.
	CurrentStage          *string
	CurrentStageStartedAt *time.Time
	// LastStage and LastStageEndedAt are the change's latest stage run,
	// open or not, so a change between stages still names where it is;
	// LastStageEndedAt is nil while that run is open.
	LastStage        *string
	LastStageEndedAt *time.Time
	// Subagents are the change's dispatches begun and not yet ended, oldest
	// first -- an ended one of an unfinished change included when its agent,
	// resumed by SendMessage, wrote a transcript record past the row's end
	// (the end moves on when it stops again), its latest row standing for it --
	// less those of an ended stage run, which never got their end,
	// unless bound to a /flow-interactive request still open, whose executor
	// outlives the stage run open when it began; RepoRoots are where its tasks.md lives: its recorded worktrees,
	// then its project's main checkout, which keeps the archived plan once
	// cleanup removed the worktrees.
	Subagents []ActiveDispatch
	RepoRoots []string
	// SelfReviewRoots are the recorded worktrees of the change's self-review
	// sub-run, the change self-review-<name> /flow-self-review starts in
	// whichever project hosts the tooling -- where its own plan lives --
	// then that project's main checkout.
	SelfReviewRoots []string
	// CommittedTasks are the task ids an implementer dispatch committed.
	CommittedTasks []string
	// SessionSeenAt is when the harvester last read new transcript lines of
	// the open or latest run's session -- main thread or subagent -- so a
	// session working with no stage or dispatch open still reads as alive.
	// Nil for a finished change, which the board never shows as live.
	SessionSeenAt *time.Time
	// OpenStageDispatches counts the dispatches begun since the open stage
	// run started, ended or not; zero without an open stage. With none of
	// them still running, the stage's agents are done and main is wrapping up.
	OpenStageDispatches int
	DoneTasks           *int
	Activity            *string
	ActivityDetail      *string
	ActivitySince       *time.Time
	// Command is the command of the change's latest stage run, nil without
	// one; Requests are its /flow-interactive requests in n order, each
	// State derived by requestState (KAN-1061).
	Command  *string
	Requests []records.Request
	// FixRounds is main's highest review-panel round (panel-<N>) plus the
	// highest verify-fix-<N> or visual-verify-fix-<N> (one In-run fix round
	// per <N>, counted across both stages) and each other fix
	// dispatch outside the panel (full-suite-fix-1, a panel-fix row inline and
	// an implementer row under sdd), ReviewerRuns
	// its reviewer dispatches outside the self-review; SelfReviewFixRounds is
	// the self-review's highest -review-<N> or -fix-<N>, SelfReviewReviewerRuns
	// its reviewer dispatches bar the analysis -pass -- each read from the
	// change and its self-review-<name> sub-run, zero when none ran.
	FixRounds, ReviewerRuns, SelfReviewFixRounds, SelfReviewReviewerRuns int
	// PanelRuns counts main's review-panel rounds (panel-<N>), FullPanelRuns
	// those whose reviewers covered as many slots as its widest round did.
	PanelRuns, FullPanelRuns int
	// Critical, Important and Minor count main's panel findings by severity,
	// its recorded synonyms folded in (blocking/severe, major/high, the rest);
	// the SelfReview twins count the change's self-review findings graded so.
	Critical, Important, Minor                               int
	SelfReviewCritical, SelfReviewImportant, SelfReviewMinor int
}

// ActiveDispatch is one running subagent: its role, the plan task it works
// on, its dispatch key, and the model, exact version and effort it runs at --
// Model and Effort the served ones the harvest recorded in its metrics, else
// the requested labels (readers-prefer-served-metrics).
type ActiveDispatch struct {
	Role         string    `json:"role"`
	TaskID       *string   `json:"taskId,omitempty"`
	Key          *string   `json:"key,omitempty"`
	Model        string    `json:"model"`
	ModelVersion *string   `json:"modelVersion,omitempty"`
	Effort       *string   `json:"effort,omitempty"`
	StartedAt    time.Time `json:"startedAt"`
	// Inline is a dispatch the main session runs itself (agent_id
	// "inline"), not a subagent.
	Inline bool `json:"inline,omitempty"`
	// CostUsd is the dispatch row's own metrics.cost_usd, a breakdown of
	// its stage's cost: the stage run's models.<m> already holds those
	// tokens, so no total adds it.
	CostUsd *float64 `json:"costUsd,omitempty"`
}

// signalErrorsExpr is one stage run's tool and API errors, main and
// sidechain, each counted only where the signal is a JSON number. Four
// plain terms rather than an unnest per row: the board pays this per stage
// run of every change it lists.
const signalErrorsExpr = `(CASE WHEN jsonb_typeof(sr.metrics #> '{signals,main,tool_errors}') = 'number' THEN (sr.metrics #>> '{signals,main,tool_errors}')::int ELSE 0 END
	+ CASE WHEN jsonb_typeof(sr.metrics #> '{signals,main,api_errors}') = 'number' THEN (sr.metrics #>> '{signals,main,api_errors}')::int ELSE 0 END
	+ CASE WHEN jsonb_typeof(sr.metrics #> '{signals,sidechain,tool_errors}') = 'number' THEN (sr.metrics #>> '{signals,sidechain,tool_errors}')::int ELSE 0 END
	+ CASE WHEN jsonb_typeof(sr.metrics #> '{signals,sidechain,api_errors}') = 'number' THEN (sr.metrics #>> '{signals,sidechain,api_errors}')::int ELSE 0 END)`

// LiveStateBoard lists every change updated within period, plus every
// unfinished change -- or finished one with an open stage run -- whenever
// it was last updated, optionally
// restricted to one project. A period containing no changes returns an
// empty slice, never an error.
func (s *Store) LiveStateBoard(ctx context.Context, period Period, project, change *string) ([]LiveStateRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.project_key, c.name, c.state, c.updated_at, c.updated_by,
		       first_obs.total_tasks, latest_obs.total_tasks,
		       totals.runs, totals.cost, totals.wall_ms, totals.errors,
		       win.d1, win.d7, win.d30,
		       open_run.stage, open_run.started_at, last_run.stage, last_run.ended_at, done.tasks, subs.list, roots.list, sr_roots.list, committed.list, seen.at, staged.n,
		       sa.state, sa.detail, sa.updated_at, last_run.command, reqs.list,
		       rev.fix_rounds, rev.reviewer_runs, rev.sr_fix_rounds, rev.sr_reviewer_runs, panels.runs, panels.full,
		       cim.c, cim.i, cim.m, sr_cim.c, sr_cim.i, sr_cim.m
		FROM changes c
		LEFT JOIN LATERAL (
			SELECT t.total_tasks
			FROM change_task_counts t
			WHERE t.change_id = c.id
			ORDER BY t.observed_at, t.id
			LIMIT 1
		) first_obs ON true
		LEFT JOIN LATERAL (
			SELECT t.total_tasks
			FROM change_task_counts t
			WHERE t.change_id = c.id
			ORDER BY t.observed_at DESC, t.id DESC
			LIMIT 1
		) latest_obs ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS runs,
			       COALESCE(SUM(r.cost), 0)::float8 AS cost,
			       COALESCE(SUM(r.wall_ms), 0)::bigint AS wall_ms,
			       COALESCE(SUM(r.errors), 0)::int AS errors
			FROM (
				SELECT SUM(`+stageRunCostExpr+`) AS cost,
				       CASE WHEN bool_and(sr.ended_at IS NOT NULL)
				            THEN floor(EXTRACT(EPOCH FROM MAX(sr.ended_at) - MIN(sr.started_at)) * 1000)
				            ELSE 0 END AS wall_ms,
				       SUM(`+signalErrorsExpr+`) AS errors
				FROM stage_runs sr
				WHERE sr.change_id = c.id
				GROUP BY COALESCE(sr.session_token, 'stage-' || sr.id)
			) r
		) totals ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(SUM(`+stageRunCostExpr+`) FILTER (WHERE sr.started_at >= now() - interval '1 day'), 0)::float8 AS d1,
			       COALESCE(SUM(`+stageRunCostExpr+`) FILTER (WHERE sr.started_at >= now() - interval '7 days'), 0)::float8 AS d7,
			       COALESCE(SUM(`+stageRunCostExpr+`) FILTER (WHERE sr.started_at >= now() - interval '30 days'), 0)::float8 AS d30
			FROM stage_runs sr
			WHERE sr.change_id = c.id
		) win ON true
		LEFT JOIN LATERAL (
			SELECT sr.stage, sr.started_at, sr.session_id
			FROM stage_runs sr
			WHERE sr.change_id = c.id AND sr.ended_at IS NULL
			ORDER BY sr.started_at DESC, sr.id DESC
			LIMIT 1
		) open_run ON true
		LEFT JOIN LATERAL (
			SELECT sr.stage, sr.ended_at, sr.session_id, sr.command
			FROM stage_runs sr
			WHERE sr.change_id = c.id
			ORDER BY sr.started_at DESC, sr.id DESC
			LIMIT 1
		) last_run ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(jsonb_agg(jsonb_build_object(
			         'role', d.role, 'taskId', d.task_id, 'key', d.dispatch_key,
			         'model', COALESCE(NULLIF(d.metrics->>'modelVersion', ''), d.model),
			         'modelVersion', d.metrics->>'modelVersion',
			         'effort', COALESCE(NULLIF(d.metrics->>'effort', ''), d.effort), 'startedAt', d.started_at,
			         'inline', d.agent_id IS NOT DISTINCT FROM 'inline',
			         'costUsd', (d.metrics->>'cost_usd')::float8
			       ) ORDER BY d.started_at, d.id), '[]'::jsonb) AS list
			FROM dispatches d
			WHERE d.change_id = c.id AND d.started_at IS NOT NULL
			  -- The plain qual runs before every subplan, so an ended row of a finished change or an inline one probes nothing.
			  AND (d.ended_at IS NULL OR c.state <> 'FINISHED' AND d.agent_id <> 'inline')
			  AND (d.ended_at IS NULL
			       OR EXISTS (SELECT 1 FROM harvest_offsets h
			                  WHERE substring(h.transcript_path FROM '/agent-([0-9a-z]+)\.jsonl$') = d.agent_id
			                    AND h.last_record_at > d.ended_at)
			          AND NOT EXISTS (SELECT 1 FROM dispatches e WHERE e.change_id = d.change_id AND e.agent_id = d.agent_id AND e.started_at > d.started_at))
			  AND (EXISTS (SELECT 1 FROM requests rq WHERE rq.change_id = d.change_id AND rq.n = d.request AND rq.outcome IS NULL)
			       OR NOT EXISTS (SELECT 1 FROM stage_runs sr WHERE sr.id = d.stage_run_id AND sr.ended_at IS NOT NULL))
		) subs ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(array_agg(cr.repo_root ORDER BY cr.repo_root), '{}')
			       || ARRAY(SELECT p.main_checkout_path FROM projects p WHERE p.project_key = c.project_key) AS list
			FROM change_repos cr
			WHERE cr.change_id = c.id
		) roots ON true
		LEFT JOIN LATERAL (
			SELECT ARRAY(SELECT cr.repo_root FROM changes sr JOIN change_repos cr ON cr.change_id = sr.id
			             WHERE sr.name = 'self-review-' || c.name ORDER BY cr.repo_root)
			       || ARRAY(SELECT p.main_checkout_path FROM changes sr JOIN projects p ON p.project_key = sr.project_key
			                WHERE sr.name = 'self-review-' || c.name ORDER BY p.project_key) AS list
		) sr_roots ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(array_agg(DISTINCT d.task_id), '{}') AS list
			FROM dispatches d
			WHERE d.change_id = c.id AND dispatch_class(d.role) = 'implementer' AND d.commit_sha IS NOT NULL AND d.task_id IS NOT NULL
		) committed ON true
		LEFT JOIN LATERAL (
			SELECT MAX(h.updated_at) AS at
			FROM harvest_offsets h
			WHERE c.state <> 'FINISHED'
			  AND COALESCE(open_run.session_id, last_run.session_id) IS NOT NULL
			  AND h.transcript_path LIKE '%' || COALESCE(open_run.session_id, last_run.session_id) || '%'
		) seen ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS n
			FROM dispatches d
			WHERE d.change_id = c.id AND open_run.started_at IS NOT NULL AND d.started_at >= open_run.started_at
		) staged ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(jsonb_agg(jsonb_build_object(
			         'n', requests.n, 'title', requests.title, 'brainstormReason', requests.brainstorm_reason,
			         'receivedAt', requests.received_at, 'endedAt', requests.ended_at, 'outcome', COALESCE(requests.outcome, ''),
			         'commitSha', COALESCE(requests.commit_sha, ''), 'baseSha', COALESCE(requests.base_sha, ''), 'reason', requests.reason,
			         'started', `+requestStarted+`
			       ) ORDER BY requests.n), '[]'::jsonb) AS list
			FROM requests
			WHERE requests.change_id = c.id
		) reqs ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(MAX(substring(d.dispatch_key FROM '^panel-(\d+)-')::int) FILTER (WHERE NOT d.sr), 0)
			       + COALESCE(MAX(substring(d.dispatch_key FROM '^(?:visual-)?verify-fix-(\d+)')::int) FILTER (WHERE NOT d.sr), 0)
			       + (COUNT(*) FILTER (WHERE dispatch_class(d.role) = 'panel-fix' AND NOT d.sr AND d.dispatch_key NOT LIKE 'panel%' AND d.dispatch_key NOT LIKE '%verify-fix-%' AND d.dispatch_key !~ '^tasks?-[0-9+]+-implementer-(fix|recommit)-'))::int
			       + (COUNT(*) FILTER (WHERE NOT d.sr AND d.dispatch_key ~ '^tasks?-[0-9+]+-implementer-fix-[0-9]+$'))::int
			       + (COUNT(*) FILTER (WHERE dispatch_class(d.role) = 'implementer' AND NOT d.sr AND d.dispatch_key ~ '^full-suite-fix-[0-9]+$'))::int AS fix_rounds,
			       (COUNT(*) FILTER (WHERE dispatch_class(d.role) = 'reviewer' AND NOT d.sr))::int AS reviewer_runs,
			       COALESCE(MAX(substring(d.dispatch_key FROM '-(?:review-|fix-v?)(\d+)$')::int) FILTER (WHERE d.sr), 0) AS sr_fix_rounds,
			       (COUNT(*) FILTER (WHERE dispatch_class(d.role) = 'reviewer' AND d.sr AND d.dispatch_key NOT LIKE '%-pass'))::int AS sr_reviewer_runs
			FROM (
				-- Two arms, not one OR: an OR across change ids scans every dispatch per change instead of probing dispatches_change_id.
				-- No row matches both arms, since a change is never its own self-review-<name>.
				SELECT d.role, COALESCE(d.dispatch_key, '') AS dispatch_key,
				       d.dispatch_key LIKE 'self-review-%' AS sr
				FROM dispatches d
				WHERE d.change_id = c.id
				UNION ALL
				SELECT d.role, COALESCE(d.dispatch_key, ''), true
				FROM changes s
				JOIN dispatches d ON d.change_id = s.id
				WHERE s.name = 'self-review-' || c.name
			) d
		) rev ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS runs, (COUNT(*) FILTER (WHERE p.slots = p.widest))::int AS full
			FROM (
				SELECT COUNT(DISTINCT COALESCE(d.slot, regexp_replace(d.dispatch_key, '^panel-\d+-', ''))) AS slots,
				       MAX(COUNT(DISTINCT COALESCE(d.slot, regexp_replace(d.dispatch_key, '^panel-\d+-', '')))) OVER () AS widest
				FROM dispatches d
				WHERE d.change_id = c.id AND dispatch_class(d.role) = 'reviewer' AND d.dispatch_key ~ '^panel-\d+-'
				GROUP BY substring(d.dispatch_key FROM '^panel-(\d+)-')
			) p
		) panels ON true
		LEFT JOIN LATERAL (
			SELECT (COUNT(*) FILTER (WHERE lower(f.severity) IN ('critical', 'blocking', 'severe')))::int AS c,
			       (COUNT(*) FILTER (WHERE lower(f.severity) IN ('important', 'major', 'high')))::int AS i,
			       (COUNT(*) FILTER (WHERE lower(f.severity) NOT IN ('critical', 'blocking', 'severe', 'important', 'major', 'high')))::int AS m
			FROM findings f
			WHERE f.change_id = c.id
		) cim ON true
		LEFT JOIN LATERAL (
			SELECT (COUNT(*) FILTER (WHERE s.severity = 'critical'))::int AS c,
			       (COUNT(*) FILTER (WHERE s.severity = 'important'))::int AS i,
			       (COUNT(*) FILTER (WHERE s.severity = 'minor'))::int AS m
			FROM self_review_findings s
			WHERE s.change = c.name AND s.project_key = c.project_key
		) sr_cim ON true
		LEFT JOIN session_activity sa ON sa.session_id = COALESCE(open_run.session_id, last_run.session_id)
		LEFT JOIN LATERAL (
			SELECT CASE WHEN COUNT(*) = 0 THEN NULL
			            ELSE (COUNT(DISTINCT d.task_id) FILTER (WHERE d.commit_sha IS NOT NULL AND d.task_id IS NOT NULL))::int
			       END AS tasks
			FROM dispatches d
			WHERE d.change_id = c.id AND dispatch_class(d.role) = 'implementer'
		) done ON true
		WHERE ((c.updated_at >= $1 AND c.updated_at < $2) OR c.state <> 'FINISHED'
		       OR EXISTS (SELECT 1 FROM stage_runs sr WHERE sr.change_id = c.id AND sr.ended_at IS NULL))
		  AND ($3::text IS NULL OR c.project_key = $3)
		  AND ($4::text IS NULL OR c.name = $4)
		ORDER BY c.updated_at DESC, c.project_key, c.name
	`, period.From, period.To, project, change)
	if err != nil {
		return nil, fmt.Errorf("store: live state board: %w", err)
	}
	defer rows.Close()

	var out []LiveStateRow
	for rows.Next() {
		var (
			row   LiveStateRow
			state string
			subs  []byte
			reqs  []byte
		)
		if err := rows.Scan(&row.ProjectKey, &row.Name, &state, &row.UpdatedAt, &row.UpdatedBy,
			&row.PlannedTasks, &row.CurrentTasks,
			&row.RunCount, &row.CostUsd, &row.WallClockMs, &row.Errors,
			&row.Cost24h, &row.Cost7d, &row.Cost30d,
			&row.CurrentStage, &row.CurrentStageStartedAt, &row.LastStage, &row.LastStageEndedAt, &row.DoneTasks, &subs, &row.RepoRoots, &row.SelfReviewRoots, &row.CommittedTasks, &row.SessionSeenAt, &row.OpenStageDispatches,
			&row.Activity, &row.ActivityDetail, &row.ActivitySince, &row.Command, &reqs,
			&row.FixRounds, &row.ReviewerRuns, &row.SelfReviewFixRounds, &row.SelfReviewReviewerRuns, &row.PanelRuns, &row.FullPanelRuns,
			&row.Critical, &row.Important, &row.Minor, &row.SelfReviewCritical, &row.SelfReviewImportant, &row.SelfReviewMinor); err != nil {
			return nil, fmt.Errorf("store: live state board: scan: %w", err)
		}
		if err := json.Unmarshal(subs, &row.Subagents); err != nil {
			return nil, fmt.Errorf("store: live state board: subagents: %w", err)
		}
		if row.Requests, err = boardRequests(reqs); err != nil {
			return nil, fmt.Errorf("store: live state board: requests: %w", err)
		}
		row.State = State(state)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: live state board: %w", err)
	}
	return out, nil
}

// boardRequests decodes LiveStateBoard's requests list, each with whether
// a stage run carries it, into requests whose State requestState derives.
func boardRequests(list []byte) ([]records.Request, error) {
	var raw []struct {
		records.Request
		Started bool `json:"started"`
	}
	if err := json.Unmarshal(list, &raw); err != nil {
		return nil, err
	}
	var out []records.Request
	for _, r := range raw {
		r.State = requestState(r.Outcome, r.Started)
		out = append(out, r.Request)
	}
	return out, nil
}

// CostPerChangeRow is one change's cost, broken down by command and stage,
// for one period. RunCount is every stage run in the group; MeasuredRuns
// is how many of them carried a "tokens" key at all -- the rest are
// excluded from every token figure below rather than averaged in as zero,
// per the metrics bag's absence-is-not-a-value rule. MainTokens and
// SidechainTokens total the metrics bag's tokens.main and tokens.sidechain
// buckets' own fields (internal/harvest.Bucket's shape) separately, so a
// dispatching command's own cost stays distinguishable from what it
// dispatched. A bucket that was never written (no "main" or "sidechain"
// key at all) contributes nothing to its side's total rather than a
// recorded zero -- distinct from a bucket that was written with every
// field at zero, which is a real, measured absence-of-usage.
type CostPerChangeRow struct {
	ProjectKey string
	ChangeName string
	Command    string
	Stage      string

	RunCount     int
	MeasuredRuns int

	TotalTokensInput *int64
	MeanTokensInput  *float64
	TotalCostUSD     *float64
	TotalDurationMs  *int64

	MainTokens      *int64
	SidechainTokens *int64
}

// CostPerChange returns end-to-end cost broken down by change, command and
// stage, for every stage run starting within period and, when project is
// non-nil, belonging to that project. A multi-repository change is one
// unit here: rows group by the change's identity, never by its individual
// repositories.
//
// model, when non-nil, restricts to stage runs whose metrics bag's "models"
// object recorded that model (sr.metrics->'models' ? *model) -- never the
// retired scalar "model" key, which nothing has written since task 22 --
// and every token and cost figure the row reports is that model's own
// bucket (metrics.models.<model>), not the whole run's: a two-model run
// costing $61.10 across Opus and Sonnet, filtered to Sonnet, reports
// Sonnet's own $19.90, never the run's $61.10 (which would attribute the
// Opus parent to Sonnet) and never $0 (which would read as "Sonnet was
// never used"). A run whose metrics carry no "models" key at all matches
// no model filter, per this task's own absence-is-not-a-match rule
// (task 21, step 2) -- store.CountRunsWithoutModel answers how many such
// runs a filtered caller silently excluded.
func (s *Store) CostPerChange(ctx context.Context, period Period, project, model, change *string) ([]CostPerChangeRow, error) {
	rows, err := s.pool.Query(ctx, `
		WITH scoped AS (
			SELECT
				c.project_key, c.name, sr.command, sr.stage, sr.started_at, sr.ended_at,
				CASE WHEN $4::text IS NULL THEN sr.metrics->'tokens'
				     ELSE sr.metrics->'models'->$4::text->'tokens' END AS tok,
				CASE WHEN $4::text IS NULL THEN (sr.metrics->>'cost_usd')::numeric
				     ELSE (sr.metrics->'models'->$4::text->>'cost_usd')::numeric END AS cost
			FROM stage_runs sr
			JOIN changes c ON c.id = sr.change_id
			WHERE sr.started_at >= $1 AND sr.started_at < $2
			  AND ($3::text IS NULL OR c.project_key = $3)
			  AND ($4::text IS NULL OR sr.metrics->'models' ? $4)
			  AND ($5::text IS NULL OR c.name = $5)
		)
		SELECT
			project_key, name, command, stage,
			COUNT(*) AS run_count,
			COUNT(*) FILTER (WHERE tok IS NOT NULL) AS measured_runs,
			SUM(
				CASE WHEN tok IS NOT NULL THEN
					COALESCE((tok->'main'->>'input')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'input')::numeric, 0)
				END
			) AS total_tokens_input,
			AVG(
				CASE WHEN tok IS NOT NULL THEN
					COALESCE((tok->'main'->>'input')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'input')::numeric, 0)
				END
			) AS mean_tokens_input,
			SUM(cost) AS total_cost_usd,
			SUM(
				CASE WHEN ended_at IS NOT NULL
				THEN EXTRACT(EPOCH FROM (ended_at - started_at)) * 1000
				END
			)::bigint AS total_duration_ms,
			SUM(
				CASE WHEN tok->'main' IS NOT NULL THEN
					COALESCE((tok->'main'->>'input')::numeric, 0)
					+ COALESCE((tok->'main'->>'output')::numeric, 0)
					+ COALESCE((tok->'main'->>'cache_creation')::numeric, 0)
					+ COALESCE((tok->'main'->>'cache_read')::numeric, 0)
					+ COALESCE((tok->'main'->>'thinking')::numeric, 0)
				END
			) AS main_tokens,
			SUM(
				CASE WHEN tok->'sidechain' IS NOT NULL THEN
					COALESCE((tok->'sidechain'->>'input')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'output')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'cache_creation')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'cache_read')::numeric, 0)
					+ COALESCE((tok->'sidechain'->>'thinking')::numeric, 0)
				END
			) AS sidechain_tokens
		FROM scoped
		GROUP BY project_key, name, command, stage
		ORDER BY project_key, name, command, stage
	`, period.From, period.To, project, model, change)
	if err != nil {
		return nil, fmt.Errorf("store: cost per change: %w", err)
	}
	defer rows.Close()

	var out []CostPerChangeRow
	for rows.Next() {
		var row CostPerChangeRow
		if err := rows.Scan(
			&row.ProjectKey, &row.ChangeName, &row.Command, &row.Stage,
			&row.RunCount, &row.MeasuredRuns,
			&row.TotalTokensInput, &row.MeanTokensInput, &row.TotalCostUSD, &row.TotalDurationMs,
			&row.MainTokens, &row.SidechainTokens,
		); err != nil {
			return nil, fmt.Errorf("store: cost per change: scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: cost per change: %w", err)
	}
	return out, nil
}

// StageLeaderboardRow ranks one command/stage pair by cost across a
// period. Only stage runs a Price call has already costed contribute --
// an uncosted run is excluded from every figure here, never priced as
// zero.
type StageLeaderboardRow struct {
	Command  string
	Stage    string
	RunCount int

	MeanCostUSD   float64
	MedianCostUSD float64
	P90CostUSD    float64
	TotalCostUSD  float64

	// MainCostUSD is the summed main-session cost of the stage's runs: each
	// run's cost minus its own dispatch buckets' cost_usd, floored at zero;
	// a run with any bucket lacking cost_usd is left out, never priced as
	// zero. MainSharePct divides it by the total cost of the same runs,
	// times 100. Both are nil when no run yields a main figure (decision
	// leaderboard-main-columns).
	MainCostUSD  *float64
	MainSharePct *float64
}

// StageLeaderboard ranks every costed command/stage pair by total cost
// across period, optionally restricted to one project, uncapped (design.md's
// leaderboard-transport-uncapped); each row also carries mean, median and p90.
// A retired stage key counts under the slim stage stages.Retired maps it to,
// one change's (and request's) retired pieces of that stage folding into one
// run; a run recorded under a slim key stays its own run.
//
// model, when non-nil, restricts to stage runs whose metrics recorded that
// model (per CostPerChange's own doc comment) and ranks by that model's own
// cost_usd bucket, never the run's total; its main figure then subtracts
// only the dispatch buckets that model served, a bucket's served model read
// as dispatchBucket.servedModel reads it (pricing.go).
func (s *Store) StageLeaderboard(ctx context.Context, period Period, project, model *string) ([]StageLeaderboardRow, error) {
	var retiredFrom, retiredTo []string
	for from, to := range stages.Retired {
		retiredFrom, retiredTo = append(retiredFrom, from), append(retiredTo, to)
	}
	rows, err := s.pool.Query(ctx, `
		WITH costed AS (
			SELECT sr.command,
				COALESCE(($6::text[])[array_position($5::text[], sr.stage)], sr.stage) AS stage,
				-- A retired key's runs are pieces of one slim stage: one per change and request.
				CASE WHEN sr.stage = ANY($5::text[]) THEN 'r:' || sr.change_id || ':' || COALESCE(sr.request_n, -1)
				     ELSE 's:' || sr.id END AS run,
				CASE WHEN $4::text IS NULL THEN (sr.metrics->>'cost_usd')::numeric
				     ELSE (sr.metrics->'models'->$4::text->>'cost_usd')::numeric END AS cost,
				d.dispatch_sum, d.missing
			FROM stage_runs sr
			JOIN changes c ON c.id = sr.change_id
			CROSS JOIN LATERAL (
				SELECT COALESCE(SUM((b.value->>'cost_usd')::numeric) FILTER (
				           WHERE $4::text IS NULL OR COALESCE((
				               SELECT sm.key FROM jsonb_each_text(
				                   CASE WHEN jsonb_typeof(b.value->'signals'->'served_models') = 'object'
				                        THEN b.value->'signals'->'served_models' ELSE '{}'::jsonb END) sm
				               WHERE sm.value::int > 0
				               ORDER BY sm.value::int DESC, sm.key LIMIT 1),
				               b.value->>'model') = $4::text), 0) AS dispatch_sum,
				       COALESCE(bool_or(NOT b.value ? 'cost_usd'), false) AS missing
				FROM jsonb_each(CASE WHEN jsonb_typeof(sr.metrics->'dispatches') = 'object'
				                     THEN sr.metrics->'dispatches' ELSE '{}'::jsonb END) b
			) d
			WHERE sr.started_at >= $1 AND sr.started_at < $2
			  AND ($3::text IS NULL OR c.project_key = $3)
			  AND ($4::text IS NULL OR sr.metrics->'models' ? $4)
			  AND (CASE WHEN $4::text IS NULL THEN sr.metrics ? 'cost_usd'
			            ELSE sr.metrics->'models'->$4::text ? 'cost_usd' END)
		), mained AS (
			SELECT command, stage, SUM(cost) AS cost,
				CASE WHEN bool_or(missing) THEN NULL ELSE SUM(GREATEST(cost - dispatch_sum, 0)) END AS main
			FROM costed
			GROUP BY command, stage, run
		)
		SELECT
			command, stage, COUNT(*),
			AVG(cost),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY cost),
			percentile_cont(0.9) WITHIN GROUP (ORDER BY cost),
			SUM(cost),
			SUM(main)::float8,
			(SUM(main) * 100 / NULLIF(SUM(cost) FILTER (WHERE main IS NOT NULL), 0))::float8
		FROM mained
		GROUP BY command, stage
		ORDER BY SUM(cost) DESC, command, stage
	`, period.From, period.To, project, model, retiredFrom, retiredTo)
	if err != nil {
		return nil, fmt.Errorf("store: stage leaderboard: %w", err)
	}
	defer rows.Close()

	var out []StageLeaderboardRow
	for rows.Next() {
		var row StageLeaderboardRow
		if err := rows.Scan(&row.Command, &row.Stage, &row.RunCount, &row.MeanCostUSD, &row.MedianCostUSD, &row.P90CostUSD, &row.TotalCostUSD, &row.MainCostUSD, &row.MainSharePct); err != nil {
			return nil, fmt.Errorf("store: stage leaderboard: scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: stage leaderboard: %w", err)
	}
	return out, nil
}

// ProjectSpend is one project's summed stage-run cost within a period.
type ProjectSpend struct {
	ProjectKey   string
	TotalCostUSD float64
}

// StageLeaderboardProjects sums each project's costed stage runs within
// period, spend descending -- the same window and costed-run filter
// StageLeaderboard applies with no model, and no project restriction, so a
// project with no costed run in the window is absent (design.md's
// leaderboard-project-spend-method).
func (s *Store) StageLeaderboardProjects(ctx context.Context, period Period) ([]ProjectSpend, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.project_key, SUM((sr.metrics->>'cost_usd')::numeric)::float8
		FROM stage_runs sr
		JOIN changes c ON c.id = sr.change_id
		WHERE sr.started_at >= $1 AND sr.started_at < $2
		  AND sr.metrics ? 'cost_usd'
		GROUP BY c.project_key
		ORDER BY 2 DESC, 1
	`, period.From, period.To)
	if err != nil {
		return nil, fmt.Errorf("store: stage leaderboard projects: %w", err)
	}
	defer rows.Close()

	var out []ProjectSpend
	for rows.Next() {
		var p ProjectSpend
		if err := rows.Scan(&p.ProjectKey, &p.TotalCostUSD); err != nil {
			return nil, fmt.Errorf("store: stage leaderboard projects: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: stage leaderboard projects: %w", err)
	}
	return out, nil
}

// TrendChange is one finished change within a trend query: the Wednesday
// 00:00 UTC week it finished in, the command of its first stage run, its
// project and its whole-life cost.
type TrendChange struct {
	Week       time.Time
	Command    string
	ProjectKey string
	CostUSD    float64
}

// TrendFinishedChanges returns one row per change finished in period
// (decision trend-endpoint-per-change-rows), ordered by finish instant, so
// the view computes every filter and aggregate client-side from one
// request. Everything derives from existing rows (decision
// trend-derived-no-column): a finished change is state FINISHED and not
// withdrawn, finishing at updated_at; its cost is
// the sum of stageRunCostExpr over its stage runs, and a change with no
// costed run is absent, never $0; its week is WeeklyCosts' Wednesday
// bucket; its command is that of its first stage run by started_at. A
// change's self-review pass, recorded as its own change
// self-review-<name> (in whichever project), adds to <name>'s cost; it and a
// pipeline-fix-<k> tooling change are never rows of their own.
func (s *Store) TrendFinishedChanges(ctx context.Context, period Period) ([]TrendChange, error) {
	rows, err := s.pool.Query(ctx, `
		WITH costed AS (
			SELECT sr.change_id, SUM(`+stageRunCostExpr+`) AS cost
			FROM stage_runs sr
			GROUP BY sr.change_id
			HAVING SUM(`+stageRunCostExpr+`) IS NOT NULL
		),
		first_cmd AS (
			SELECT DISTINCT ON (change_id) change_id, command
			FROM stage_runs
			ORDER BY change_id, started_at, id
		)
		SELECT
			date_trunc('week', c.updated_at - interval '2 days', 'UTC') + interval '2 days',
			f.command, c.project_key, k.cost + COALESCE((
				SELECT SUM(sk.cost) FROM changes sc JOIN costed sk ON sk.change_id = sc.id
				WHERE sc.name = 'self-review-' || c.name), 0)
		FROM changes c
		JOIN costed k ON k.change_id = c.id
		JOIN first_cmd f ON f.change_id = c.id
		WHERE c.state = 'FINISHED' AND NOT c.withdrawn
		  AND c.name NOT LIKE 'self-review-%' AND c.name NOT LIKE 'pipeline-fix-%'
		  AND c.updated_at >= $1 AND c.updated_at < $2
		ORDER BY c.updated_at, c.id
	`, period.From, period.To)
	if err != nil {
		return nil, fmt.Errorf("store: trend finished changes: %w", err)
	}
	defer rows.Close()

	var out []TrendChange
	for rows.Next() {
		var r TrendChange
		if err := rows.Scan(&r.Week, &r.Command, &r.ProjectKey, &r.CostUSD); err != nil {
			return nil, fmt.Errorf("store: trend finished changes: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: trend finished changes: %w", err)
	}
	return out, nil
}

// weeklyCostStages are the stage keys each WeeklyCosts category counts,
// drawn from the stages vocabulary; TestWeeklyCostStagesAreDeclared fails on
// a key it does not declare, so a rename there cannot silently move cost
// into overall-only. Each category lists its stages.Table key and every
// stages.Retired key mapped to it.
var weeklyCostStages = struct {
	selfReview                       string
	planning, implementation, review []string
	verify                           []string
}{
	selfReview:     "flow.self-review",
	verify:         withRetired("flow.verify", "flow.visual-verify"),
	planning:       withRetired("flow.plan"),
	implementation: withRetired("flow.implement"),
	review:         withRetired("flow.review"),
}

// withRetired returns keys plus every stages.Retired key mapped to one of
// them, so a category counts what its mark replaced.
func withRetired(keys ...string) []string {
	out := slices.Clone(keys)
	for old, now := range stages.Retired {
		if slices.Contains(keys, now) {
			out = append(out, old)
		}
	}
	return out
}

// WeeklyCostPoint is one Wednesday-to-Wednesday week's cost totals: overall,
// the five pipeline categories, and Other -- every run in none of them, so
// the categories and Other add up to overall (decision other-category). A
// category with no costed run that week is nil, never 0.
type WeeklyCostPoint struct {
	Week          time.Time
	OverallUSD    *float64
	PlanningUSD   *float64
	ImplementUSD  *float64
	ReviewUSD     *float64
	SelfReviewUSD *float64
	// VisualVerifyUSD is the verify category: it counts flow.verify, which now holds visual verification.
	VisualVerifyUSD *float64
	OtherUSD        *float64
}

// WeeklyCosts buckets cost by week starting Wednesday 00:00 UTC, split by
// category from the run's stage. A self-review or pipeline-fix loop change
// is classified first, so its stages never count as planning or
// implementation; flow.visual-verify is classified after it (decision
// visual-verify-category); a stage outside every category counts in Other.
// project restricts to one project; model, when non-nil, restricts to runs
// whose metrics recorded that model and sums that model's own cost_usd.
func (s *Store) WeeklyCosts(ctx context.Context, period Period, project, model *string) ([]WeeklyCostPoint, error) {
	return s.costBuckets(ctx, period, project, model, `date_trunc('week', sr.started_at - interval '2 days', 'UTC') + interval '2 days'`)
}

// DailyCosts is WeeklyCosts per day: 24-hour buckets counted from
// period.From, so the caller's own midnight decides the day, and every day
// of [From, To) present, a day with no run zero in every column.
func (s *Store) DailyCosts(ctx context.Context, period Period, project, model *string) ([]WeeklyCostPoint, error) {
	got, err := s.costBuckets(ctx, period, project, model,
		`$1::timestamptz + floor(extract(epoch FROM sr.started_at - $1::timestamptz) / 86400)::bigint * interval '24 hours'`)
	if err != nil {
		return nil, err
	}
	byDay := make(map[time.Time]WeeklyCostPoint, len(got))
	for _, p := range got {
		byDay[p.Week.UTC()] = p
	}
	zero := func() *float64 { z := 0.0; return &z }
	var out []WeeklyCostPoint
	for d := period.From.UTC(); d.Before(period.To); d = d.Add(24 * time.Hour) {
		p, ok := byDay[d]
		if !ok {
			p = WeeklyCostPoint{Week: d, OverallUSD: zero(), PlanningUSD: zero(), ImplementUSD: zero(), ReviewUSD: zero(),
				SelfReviewUSD: zero(), VisualVerifyUSD: zero(), OtherUSD: zero()}
		}
		out = append(out, p)
	}
	return out, nil
}

// costBuckets is the shared query: bucket is a SQL expression over sr (and
// $1, the period start) naming the start instant of the bucket a run falls in.
func (s *Store) costBuckets(ctx context.Context, period Period, project, model *string, bucket string) ([]WeeklyCostPoint, error) {
	rows, err := s.pool.Query(ctx, `
		WITH r AS (
			SELECT
				`+bucket+` AS week,
				CASE WHEN $4::text IS NULL THEN (sr.metrics->>'cost_usd')::numeric
				     ELSE (sr.metrics->'models'->$4::text->>'cost_usd')::numeric END AS cost,
				CASE
					WHEN c.name LIKE 'self-review-%' OR c.name LIKE 'pipeline-fix-%' OR sr.stage = $5 THEN 'self-review'
					WHEN sr.stage = ANY($8::text[]) THEN 'planning'
					WHEN sr.stage = ANY($6::text[]) THEN 'implementation'
					WHEN sr.stage = ANY($7::text[]) THEN 'review'
					WHEN sr.stage = ANY($9::text[]) THEN 'visual-verify'
				END AS category
			FROM stage_runs sr
			JOIN changes c ON c.id = sr.change_id
			WHERE sr.started_at >= $1 AND sr.started_at < $2
			  AND ($3::text IS NULL OR c.project_key = $3)
			  AND ($4::text IS NULL OR sr.metrics->'models' ? $4)
		)
		SELECT week,
			SUM(cost),
			SUM(cost) FILTER (WHERE category = 'planning'),
			SUM(cost) FILTER (WHERE category = 'implementation'),
			SUM(cost) FILTER (WHERE category = 'review'),
			SUM(cost) FILTER (WHERE category = 'self-review'),
			SUM(cost) FILTER (WHERE category = 'visual-verify'),
			SUM(cost) FILTER (WHERE category IS NULL)
		FROM r
		GROUP BY week
		ORDER BY week
	`, period.From, period.To, project, model,
		weeklyCostStages.selfReview, weeklyCostStages.implementation, weeklyCostStages.review, weeklyCostStages.planning,
		weeklyCostStages.verify)
	if err != nil {
		return nil, fmt.Errorf("store: weekly costs: %w", err)
	}
	defer rows.Close()

	var out []WeeklyCostPoint
	for rows.Next() {
		var p WeeklyCostPoint
		if err := rows.Scan(&p.Week, &p.OverallUSD, &p.PlanningUSD, &p.ImplementUSD, &p.ReviewUSD, &p.SelfReviewUSD, &p.VisualVerifyUSD, &p.OtherUSD); err != nil {
			return nil, fmt.Errorf("store: weekly costs: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: weekly costs: %w", err)
	}
	return out, nil
}

// WeeklyModelEffortPoint is one week's cost for one model and effort: a
// dispatch effort, "default" for a dispatch with none served, or
// "session" for the parent session's own share of that model's cost.
type WeeklyModelEffortPoint struct {
	Week    time.Time
	Model   string
	Effort  string
	CostUSD float64
}

// WeeklyModelEffortCosts buckets cost by week (WeeklyCosts' Wednesday
// weeks) and model·effort across every project, or the one project names. A priced dispatch counts
// under its most-turns served model (dispatch-served-model) and most-turns
// served effort, else "default" (dispatch-served-effort); each stage run's
// priced model bucket, less the dispatch costs served by that model and
// floored at 0, counts as that model's "session" (session-line). Ties in
// most-turns break by key name. Rows summing to 0 are dropped; rows are
// ordered by week, model, effort. Only runs attached to a change count,
// as in WeeklyCosts.
func (s *Store) WeeklyModelEffortCosts(ctx context.Context, period Period, project *string) ([]WeeklyModelEffortPoint, error) {
	rows, err := s.pool.Query(ctx, `
		WITH sr AS (
			SELECT id, started_at,
				CASE WHEN jsonb_typeof(metrics->'dispatches') = 'object' THEN metrics->'dispatches' END AS dispatches,
				CASE WHEN jsonb_typeof(metrics->'models') = 'object' THEN metrics->'models' END AS models
			FROM stage_runs
			-- Runs attached to a change and carrying a total only, the runs
			-- WeeklyCosts' Overall sums, so the lines add up to Overall.
			WHERE started_at >= $1 AND started_at < $2 AND change_id IS NOT NULL AND metrics ? 'cost_usd'
				AND ($3::text IS NULL OR change_id IN (SELECT id FROM changes WHERE project_key = $3))
		), d AS (
			SELECT sr.id, sr.started_at, (b.value->>'cost_usd')::numeric AS cost,
				COALESCE(
					(SELECT k FROM jsonb_each(CASE WHEN jsonb_typeof(b.value->'signals'->'served_models') = 'object'
						THEN b.value->'signals'->'served_models' END) AS e(k, v) ORDER BY v DESC, k LIMIT 1),
					b.value->>'model') AS model,
				COALESCE(
					(SELECT k FROM jsonb_each(CASE WHEN jsonb_typeof(b.value->'signals'->'served_efforts') = 'object'
						THEN b.value->'signals'->'served_efforts' END) AS e(k, v) ORDER BY v DESC, k LIMIT 1),
					'default') AS effort
			FROM sr, jsonb_each(sr.dispatches) AS b
			WHERE b.value ? 'cost_usd'
		), s AS (
			SELECT sr.started_at, m.key AS model, 'session' AS effort,
				GREATEST(0, (m.value->>'cost_usd')::numeric
					- COALESCE((SELECT SUM(d.cost) FROM d WHERE d.id = sr.id AND d.model = m.key), 0)) AS cost
			FROM sr, jsonb_each(sr.models) AS m
			WHERE m.value ? 'cost_usd'
		), all_rows AS (
			SELECT started_at, model, effort, cost FROM d
			UNION ALL
			SELECT started_at, model, effort, cost FROM s
		)
		SELECT date_trunc('week', started_at - interval '2 days', 'UTC') + interval '2 days' AS week,
			model, effort, SUM(cost)
		FROM all_rows
		GROUP BY week, model, effort
		HAVING SUM(cost) <> 0
		ORDER BY week, model, effort
	`, period.From, period.To, project)
	if err != nil {
		return nil, fmt.Errorf("store: weekly model-effort costs: %w", err)
	}
	defer rows.Close()

	var out []WeeklyModelEffortPoint
	for rows.Next() {
		var p WeeklyModelEffortPoint
		if err := rows.Scan(&p.Week, &p.Model, &p.Effort, &p.CostUSD); err != nil {
			return nil, fmt.Errorf("store: weekly model-effort costs: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: weekly model-effort costs: %w", err)
	}
	return out, nil
}

// CountRunsWithoutModel returns how many stage runs starting within period
// (and, when project is non-nil, belonging to that project) recorded no
// model at all -- their metrics bag carries no "models" key, or carries it
// as an empty object or JSON null. These are the runs a model filter
// excludes on the ground of absence, not on the ground of belonging to a
// different model (task 21, step 2): a harness that wrote no readable
// transcript, for instance. It is unaffected by which model a caller is
// about to filter for, since a run with no recorded model could not have
// matched any model filter -- callers invoke this only when a model
// filter is set, so an unfiltered request never pays for it.
func (s *Store) CountRunsWithoutModel(ctx context.Context, period Period, project *string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM stage_runs sr
		JOIN changes c ON c.id = sr.change_id
		WHERE sr.started_at >= $1 AND sr.started_at < $2
		  AND ($3::text IS NULL OR c.project_key = $3)
		  AND (
			NOT (sr.metrics ? 'models')
			OR sr.metrics->'models' = 'null'::jsonb
			OR sr.metrics->'models' = '{}'::jsonb
		  )
	`, period.From, period.To, project).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("store: count runs without model: %w", err)
	}
	return count, nil
}

// ListModels returns the distinct models recorded by any stage run starting
// within period (and, when project is non-nil, belonging to that project),
// sorted -- the metrics bag's "models" object keys, obtained from the
// server rather than assumed or hard-coded, so a model used for the first
// time appears the moment it has been recorded, with no change to this
// build. A stage run recording no model contributes no key.
func (s *Store) ListModels(ctx context.Context, period Period, project *string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT key
		FROM stage_runs sr
		JOIN changes c ON c.id = sr.change_id
		CROSS JOIN LATERAL jsonb_object_keys(sr.metrics->'models') AS key
		WHERE sr.started_at >= $1 AND sr.started_at < $2
		  AND ($3::text IS NULL OR c.project_key = $3)
		ORDER BY key
	`, period.From, period.To, project)
	if err != nil {
		return nil, fmt.Errorf("store: list models: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			return nil, fmt.Errorf("store: list models: scan: %w", err)
		}
		out = append(out, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list models: %w", err)
	}
	return out, nil
}

// ReviewerRow is one review-panel slot's record across a period: how often
// it was dispatched, across how many changes, and what it found by
// severity. Experimental is true for a slot whose id carries the "exp-" prefix (design.md's
// exp-slot-prefix decision -- no schema flag, the id itself is the fact);
// Description is the slot's line in extraDispatchDescriptions, empty when
// it has none.
type ReviewerRow struct {
	Slot         string
	Experimental bool
	Description  string

	Dispatches int
	Changes    int
	Critical   int
	Important  int
	Minor      int

	// CostUSD is the slot's priced spend, PricedDispatches how many of its
	// dispatches carried a price, and Withdrawn how many of its findings
	// were withdrawn; Critical, Important and Minor exclude withdrawn ones.
	CostUSD          float64
	PricedDispatches int
	Withdrawn        int
}

// ProjectDispatches is one project's reviewer dispatch count.
type ProjectDispatches struct {
	ProjectKey string
	Dispatches int
}

// reviewerScopeSQL is the CTE chain Reviewers and ReviewerProjects share,
// so a project's dispatch count covers exactly the dispatches the rows count:
// $1/$2 the period, $3 the project and $4 the model (NULL for all), and $5
// the review kind (reviewKindSQL; "" for both).
//
// scoped_dispatches unnests a bundle once per role. It carries no cost:
// pricing is reviewerPricingSQL's, appended by Reviewers alone, so
// ReviewerProjects never reads stage_runs.
//
// finding_agg folds severities through canonical_severity() (migration
// 0049); a finding whose status begins "withdrawn" (case-insensitive)
// counts under withdrawn only.
const reviewerScopeSQL = `
		WITH scoped_dispatches AS (
			SELECT d.id, d.change_id, d.agent_id, c.project_key, s.slot
			FROM dispatches d
			JOIN changes c ON c.id = d.change_id
			CROSS JOIN LATERAL unnest(string_to_array(d.slot, '+')) AS s(slot)
			WHERE d.started_at >= $1 AND d.started_at < $2
			  AND ($3::text IS NULL OR c.project_key = $3)
			  AND ($4::text IS NULL OR d.model = $4)
			  AND ` + reviewKindSQL + `
		),
		scoped_findings AS (
			SELECT DISTINCT f.change_id, f.slot, f.ref, f.severity, f.status
			FROM findings f
			JOIN scoped_dispatches sd ON sd.id = f.dispatch_id AND sd.slot = f.slot
		),
		finding_agg AS (
			SELECT slot,
				COUNT(*) FILTER (WHERE COALESCE(status, '') ILIKE 'withdrawn%') AS withdrawn,
				COUNT(*) FILTER (WHERE COALESCE(status, '') NOT ILIKE 'withdrawn%' AND canonical_severity(severity) = 'critical') AS critical,
				COUNT(*) FILTER (WHERE COALESCE(status, '') NOT ILIKE 'withdrawn%' AND canonical_severity(severity) = 'important') AS important,
				COUNT(*) FILTER (WHERE COALESCE(status, '') NOT ILIKE 'withdrawn%' AND canonical_severity(severity) = 'minor') AS minor
			FROM scoped_findings
			GROUP BY slot
		),
		roster_slots AS (
			SELECT DISTINCT jsonb_path_query(decision, '$.panel[*].slots[*]') #>> '{}' AS slot
			FROM decisions
		)
`

// Review kinds: a panel's first round (initial) and its fix-round re-runs
// (rerun, role panel-rerun). The empty kind is both.
const (
	KindInitial = "initial"
	KindRerun   = "rerun"
)

// reviewKindSQL restricts dispatch d to the kind in $5: a reviewer-class
// dispatch, a re-run when its role is panel-rerun and an initial review otherwise.
const reviewKindSQL = `($5::text = '' OR (dispatch_class(d.role) = 'reviewer' AND ($5::text = 'rerun') = (d.role = 'panel-rerun')))`

// reviewerPricingSQL continues reviewerScopeSQL for Reviewers: it prices
// each scoped row by summing stage_runs.metrics.dispatches.<agent_id>.cost_usd
// over every stage run of the row's own change carrying that key -- the
// harvester may split one agent across the stage runs it spanned -- divided
// evenly among the scoped rows sharing that (change, agent id), so a bundle's
// roles, and several dispatch rows recorded under one agent, split the one
// bucket instead of each claiming all of it. A row with no such bucket has a
// NULL cost and is unpriced.
const reviewerPricingSQL = `,
		agent_cost AS (
			SELECT sr.change_id, e.key AS agent_id, SUM((e.value->>'cost_usd')::numeric) AS cost
			FROM stage_runs sr
			CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(sr.metrics->'dispatches') = 'object'
				THEN sr.metrics->'dispatches' ELSE '{}'::jsonb END) e
			WHERE sr.change_id IN (SELECT change_id FROM scoped_dispatches)
			  AND e.value ? 'cost_usd'
			GROUP BY sr.change_id, e.key
		),
		priced_dispatches AS (
			SELECT sd.slot, sd.change_id,
				ac.cost / COUNT(*) OVER (PARTITION BY sd.change_id, sd.agent_id) AS cost
			FROM scoped_dispatches sd
			LEFT JOIN agent_cost ac ON ac.change_id = sd.change_id AND ac.agent_id = sd.agent_id
		),
		dispatch_agg AS (
			SELECT slot, COUNT(*) AS dispatches, COUNT(DISTINCT change_id) AS changes,
				COALESCE(SUM(cost), 0)::float8 AS cost_usd, COUNT(cost) AS priced
			FROM priced_dispatches
			GROUP BY slot
		)
`

// ReviewerProjects counts each project's reviewer dispatches within period
// over reviewerScopeSQL's scope with no project or model filter -- bundles
// once per role, roster members only -- so a project's count equals the
// Reviewers rows' dispatch total under it. Count descending, then key.
func (s *Store) ReviewerProjects(ctx context.Context, period Period) ([]ProjectDispatches, error) {
	rows, err := s.pool.Query(ctx, reviewerScopeSQL+`
		SELECT sd.project_key, COUNT(*)
		FROM scoped_dispatches sd
		JOIN roster_slots rs ON rs.slot = sd.slot
		GROUP BY sd.project_key
		ORDER BY 2 DESC, 1
	`, period.From, period.To, nil, nil, "")
	if err != nil {
		return nil, fmt.Errorf("store: reviewer projects: %w", err)
	}
	defer rows.Close()

	var out []ProjectDispatches
	for rows.Next() {
		var p ProjectDispatches
		if err := rows.Scan(&p.ProjectKey, &p.Dispatches); err != nil {
			return nil, fmt.Errorf("store: reviewer projects: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: reviewer projects: %w", err)
	}
	return out, nil
}

// Reviewers reports one row per role -- design.md's "Stats views ›
// reviewers" -- for every dispatch whose slot is set and whose own
// started_at falls within period (and, when project/model is non-nil,
// matches it). It scopes on the dispatch's start, never through
// stage_run_id: that column is nullable -- a begin no stage run holds
// stays unlinked (dispatch_stage_run) -- so a join on it drops those rows.
//
// A bundle is one dispatches row whose slot carries several roles
// "+"-joined (design.md's compound-slot-one-row-per-bundle); scoped_dispatches
// unnests that column so the bundle counts once for each role it carried,
// never once under the compound string. findings.dispatch_id (the row the
// -dispatch-seq option resolves to, 0010_run_records.sql:85) is what
// scoped_findings joins on, not (change_id, slot) -- a bundle's slot column
// never equals any one role's name, so a raw-slot join would drop every
// bundled finding. A finding recorded with no dispatch seq (dispatch_id
// NULL) joins nothing and is not counted.
//
// dispatch_agg reduces scoped_dispatches to one row per slot before
// findings ever enter the query, so a slot dispatched more than once in the
// same change cannot fan a finding out into being counted twice --
// scoped_findings then joins findings to that same scope and DISTINCTs on
// the finding's own identity for the same reason. Severities fold through
// canonical_severity() (migration 0049), so every spelling a caller wrote
// ("major", "blocking", "low", any casing) lands in one of the three counts,
// and a finding whose status begins "withdrawn" counts under Withdrawn only.
// Cost and pricing are reviewerPricingSQL's. kind (KindInitial, KindRerun, or "" for both)
// keeps the dispatches of that kind and, through the join, only their findings.
//
// roster_slots is also the view's membership test: a slot is a row only
// when some recorded decision's panel names it (panel[].slots). Dispatches
// of other roles (panel-fix, runner) and one-off reviewers sometimes carry
// an invented -slot, and without this join each surfaced as a zero-findings
// row. Decisions of the retired shape name none.
func (s *Store) Reviewers(ctx context.Context, period Period, project, model *string, kind string) ([]ReviewerRow, error) {
	rows, err := s.pool.Query(ctx, reviewerScopeSQL+reviewerPricingSQL+`
		SELECT
			da.slot,
			da.slot LIKE 'exp-%' AS experimental,
			da.dispatches,
			da.changes,
			COALESCE(fa.critical, 0),
			COALESCE(fa.important, 0),
			COALESCE(fa.minor, 0),
			da.cost_usd,
			da.priced,
			COALESCE(fa.withdrawn, 0)
		FROM dispatch_agg da
		JOIN roster_slots rs ON rs.slot = da.slot
		LEFT JOIN finding_agg fa ON fa.slot = da.slot
		ORDER BY da.slot
	`, period.From, period.To, project, model, kind)
	if err != nil {
		return nil, fmt.Errorf("store: reviewers: %w", err)
	}
	defer rows.Close()

	var out []ReviewerRow
	for rows.Next() {
		var row ReviewerRow
		if err := rows.Scan(
			&row.Slot, &row.Experimental,
			&row.Dispatches, &row.Changes, &row.Critical, &row.Important, &row.Minor,
			&row.CostUSD, &row.PricedDispatches, &row.Withdrawn,
		); err != nil {
			return nil, fmt.Errorf("store: reviewers: scan: %w", err)
		}
		row.Description = extraDispatchDescriptions[row.Slot]
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: reviewers: %w", err)
	}
	return out, nil
}

// extraDispatchDescriptions describes the slots that carry one, in the words
// of the Reviews column of skills/flow/fragments/review-catalog.md.
var extraDispatchDescriptions = map[string]string{
	"test-sanity":   "Test-sanity — would each test the diff adds or changes fail if its behaviour broke",
	"performance":   "Performance — call and query cost",
	"failure-modes": "Failure-modes — error returns, timeouts, partial writes, concurrent re-entry",
	"mutation":      "Mutation — sabotage-proofing: breaks the code on purpose to prove the tests notice",
}

// AllRecordedRunsUnmeasured reports the third arm of the absence
// distinction (design.md, "the third arm of the absence distinction"):
// whether stage runs exist for period (and, when project is non-nil,
// belong to that project) and *none* of them carry a measurement. It is
// deliberately not "is the period empty" -- a period with zero runs is a
// different, already-handled case (this store's own empty-slice returns
// from every aggregation method, and (*statsHandler).recorded in
// internal/api) -- this method only ever contributes a true when it has
// first confirmed at least one run exists; a period with no runs at all
// returns false here, same as a period where every run was measured.
//
// "Measured" mirrors CostPerChangeRow.MeasuredRuns' own convention: a run
// counts as measured when its metrics bag carries a "tokens" key at all,
// regardless of that key's value -- the same absence-is-not-a-value rule
// this file applies everywhere else. A run priced at a real, measured
// zero still has "tokens", so it is never mistaken here for one that was
// never attributed.
func (s *Store) AllRecordedRunsUnmeasured(ctx context.Context, period Period, project *string) (bool, error) {
	var total, measured int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE sr.metrics ? 'tokens')
		FROM stage_runs sr
		JOIN changes c ON c.id = sr.change_id
		WHERE sr.started_at >= $1 AND sr.started_at < $2
		  AND ($3::text IS NULL OR c.project_key = $3)
	`, period.From, period.To, project).Scan(&total, &measured)
	if err != nil {
		return false, fmt.Errorf("store: all recorded runs unmeasured: %w", err)
	}
	return total > 0 && measured == 0, nil
}
