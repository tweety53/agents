package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tweety53/agents/stats/internal/stages"
)

// ErrStageRunNotFound is returned by EndStage, MergeMetrics and Price when
// no stage run exists for the given id.
var ErrStageRunNotFound = errors.New("store: stage run not found")

// ErrNilMetricsPatch is returned by MergeMetrics when patch is nil. A nil
// json.RawMessage marshals to SQL NULL, and jsonb_deep_merge(a, NULL)
// returns NULL, which the metrics column's NOT NULL constraint would then
// reject -- a caller mistake surfaced as a raw Postgres error rather than
// a typed one. No current caller passes a nil patch, but MergeMetrics
// refuses it explicitly rather than leaving that guarantee to chance.
var ErrNilMetricsPatch = errors.New("store: metrics patch must not be nil")

// ErrTooManyAttemptCollisions is returned by BeginStage when it could not
// allocate an attempt number after retrying past every concurrent
// collision it was willing to absorb. It signals contention so extreme
// that the caller, not the store, should decide what to do next -- it is
// never returned for an ordinary single collision, which BeginStage
// resolves itself by retrying.
var ErrTooManyAttemptCollisions = errors.New("store: too many concurrent attempt collisions allocating a stage run")

// ErrStageRunAlreadyClosed is returned by EndStage when the row exists but
// is already closed -- distinct from ErrStageRunNotFound, which means no
// row exists at all. design.md's end-mark-cannot-resurrect: a run a
// supersede has already closed must not be reopened, or have its outcome
// replaced, by a late end mark that resolved the row before the supersede
// landed.
var ErrStageRunAlreadyClosed = errors.New("store: stage run already closed")

// stageRunsAttemptConstraint is the name given, explicitly, to the
// UNIQUE (change_id, command, stage, attempt) constraint in
// 0003_stage_runs.sql. BeginStage checks for this exact constraint name
// rather than any unique-violation, so it never mistakes an unrelated
// conflict (for example on the stage_runs_repo_root_fk foreign key, which
// pgx also reports through the same error type) for the attempt race it
// knows how to retry.
const stageRunsAttemptConstraint = "stage_runs_attempt_key"

// stageRunsPlanAttemptConstraint is stageRunsAttemptConstraint's
// counterpart for an unattached plan session: stage_runs_attempt_key's
// UNIQUE (change_id, command, stage, attempt) never fires for two such
// rows, since Postgres treats every NULL change_id as distinct from every
// other. stage_runs_plan_attempt_key (0023_plan_sessions.sql) is the
// partial unique index -- keyed on (project_key, jira_key, command, stage,
// attempt) WHERE change_id IS NULL -- that insertPlanStageRun's retry loop
// actually relies on.
const stageRunsPlanAttemptConstraint = "stage_runs_plan_attempt_key"

// maxAttemptRetries bounds how many times BeginStage retries after losing
// an attempt-number race before giving up with
// ErrTooManyAttemptCollisions. It is set well above
// TestConcurrentBeginStageDoesNotCollide's 30 concurrent writers -- every
// one of those 30 can lose a race at most once each (the 31st write to
// land always succeeds, since only one writer can still be contending once
// 29 have already committed their distinct attempt numbers), so 30 writers
// need at most 29 retries in the worst case. This bound leaves real margin
// above that worst case rather than sitting exactly on it, so raising the
// test's concurrency slightly does not require raising this constant in
// lockstep.
const maxAttemptRetries = 100

// SupersededRun identifies one still-open stage run a begin mark closed
// as "superseded" (insertStageRunAndSupersede). BeginStage reports these
// so the marking slip a supersession records -- this session opened a
// stage while an earlier one of its own was still open -- is visible at
// write time (KAN-618), not only to a later reader of the ledger.
type SupersededRun struct {
	ID      int64
	Command string
	Stage   string
	Attempt int
}

// stageRunSupersedeLockNamespace is the first key of the two-argument
// pg_advisory_xact_lock(key1, key2) insertStageRunAndSupersede takes to
// serialise concurrent begins for one session token. Its only requirement,
// like migrationsLockKey's (migrations.go), is to be a value this package
// has chosen for this one purpose -- unlike migrationsLockKey, though,
// this lock uses the two-argument form specifically so that requirement
// is enforced by Postgres itself rather than by convention: a
// two-argument advisory lock's (key1, key2) pair lives in a keyspace
// Postgres never compares against a single-argument lock's key, so this
// value cannot collide with migrationsLockKey, or with any other
// single-bigint key this database ever takes, regardless of what either
// value is (fix round 5, finding F17).
const stageRunSupersedeLockNamespace = 185_004

// StageRun is one recorded attempt at one stage of one command, for one
// change. A nil RepoRoot means the stage belongs to the change as a whole,
// never "unknown repository" -- the same absence-is-not-a-value rule the
// metrics bag follows.
type StageRun struct {
	ID int64
	// ChangeID is 0 for a plan session not yet attached to a change
	// (0023_plan_sessions.sql).
	ChangeID int64
	RepoRoot *string
	Harness  string
	// ChangeName and ProjectKey are the owning change's public identity,
	// read back by QueryStageRuns through its changes join (KAN-537).
	// ProjectKey is the shared projectKeyExpr the allowlist's "project_key"
	// filter entry maps too, so an unattached plan session reports the
	// project it was opened against. Both are nil from
	// any read that does not join changes -- GetStageRun today -- and from
	// an unattached plan session's ChangeName.
	ChangeName *string
	ProjectKey *string
	SessionID  *string
	// SessionToken is the literal, unique correlator `stage begin` wrote
	// (KAN-172, task 1) -- present whenever SessionID is not yet resolved,
	// and left in place, unused, once binding has happened, since binding
	// is one-way (design.md's kan-172 "unbinding never happens"). A nil
	// value means this run predates the sessionToken column (the store's own
	// no-backfill rows) or, in principle, was marked by a harness build
	// that never sent one.
	SessionToken *string
	Command      string
	Stage        string
	Attempt      int
	StartedAt    time.Time
	EndedAt      *time.Time
	Outcome      *string
	Metrics      json.RawMessage
	// AutoOpened marks a run the store opened itself: a dispatch began
	// while the change had no open stage run (openAutoStageRun).
	AutoOpened bool
	// RequestN is the /flow-interactive request this run worked on
	// (0056_requests.sql), nil for a run of no request.
	RequestN *int
	// TranscriptPath and TimeSplit are the run's transcript link and its
	// stored harvest.TimeSplit (0115_time_splits.sql), read by
	// stageRunSelect only; nil until flowd's harvest tick sets them.
	TranscriptPath *string
	TimeSplit      json.RawMessage
	// SupersededRuns is set only by BeginStage, naming the still-open runs
	// its own begin closed as superseded; every read path leaves it nil.
	// See SupersededRun.
	SupersededRuns []SupersededRun
}

// BeginStageInput identifies the change a stage run belongs to by its
// public identity -- project and change name, exactly as GetChange and
// PutChange do -- rather than by the internal BIGSERIAL id, which never
// crosses the package boundary.
type BeginStageInput struct {
	ProjectKey string
	ChangeName string
	// MainCheckoutPath bootstraps the project row for a plan session, the
	// way PutChange's own bootstrap does for a change; ignored once the
	// project exists and ignored entirely when ChangeName is set.
	MainCheckoutPath string
	// JiraKey, with ChangeName empty, records a /flow-plan session that
	// has no change yet (0023_plan_sessions.sql). The row attaches to the
	// change carrying this jira_issue at insert time if one exists, and
	// PutChange backfills it otherwise.
	JiraKey string
	// RepoRoot is set when this stage ran inside one repository of a
	// multi-repository change, and left nil when it belongs to the change
	// as a whole.
	RepoRoot  *string
	Harness   string
	SessionID *string
	// SessionToken is the literal correlator to persist alongside the run,
	// so a later harvest cycle can find it in a transcript and bind
	// SessionID (KAN-172, task 2). Whether it is required at all is an
	// application-layer decision (internal/api and cmd/flow both enforce
	// it); the store persists whatever it is given, nil included.
	SessionToken *string
	Command      string
	Stage        string
	StartedAt    time.Time
	// RequestN tags the run with the /flow-interactive request it works on
	// (KAN-1061); nil for every other run. Whether a command may carry one
	// is an application-layer decision; the store persists what it is given.
	RequestN *int
}

// BeginStage records the start of one stage run and allocates its attempt
// number for the (change, command, stage) triple, so that a fix re-run is
// recorded as a new attempt rather than overwriting the one before it. It
// also closes every still-open run sharing this call's own session token
// and request that started no later than the new one, recording that run's outcome as
// "superseded" -- the only caller-visible surface of design.md's
// begin-supersedes-open-runs decision; insertStageRunAndSupersede's own
// doc comment carries the reasoning for why and how, not repeated here.
// That supersede runs on the change-attached path only: a plan session
// (ChangeName empty, JiraKey set) routes to insertPlanStageRun, which
// supersedes nothing and reports no SupersededRuns, because a plan
// session's token is shared with nothing else (its own doc comment).
//
// The change lookup and the attempt allocation both happen inside one
// INSERT ... SELECT statement -- there is no separate read of the current
// maximum attempt followed by a gated insert. Two concurrent callers for
// the same triple can still both compute the same next attempt before
// either commits; when that happens, the loser's insert collides with
// stage_runs' UNIQUE (change_id, command, stage, attempt) constraint, and
// BeginStage retries -- recomputing the maximum from what is now committed
// -- rather than the caller ever observing a torn or duplicated attempt
// number. This is the same shape changes.go already uses for the project
// bootstrap: let the database detect the race and report it as a typed,
// retryable condition, instead of a client-side check-then-act.
func (s *Store) BeginStage(ctx context.Context, in BeginStageInput) (StageRun, error) {
	if in.ChangeName == "" && in.JiraKey != "" {
		if in.ProjectKey == "" {
			return StageRun{}, fmt.Errorf("store: begin plan session: project key is required")
		}
		for range maxAttemptRetries {
			run, err := s.insertPlanStageRun(ctx, in)
			if err == nil {
				return run, nil
			}
			// A plan session racing another plan session for the same
			// (project_key, jira_key, command, stage) collides on
			// stageRunsPlanAttemptConstraint; one that resolved the same
			// existing change at insert time collides on
			// stageRunsAttemptConstraint instead, exactly as
			// insertStageRunAndSupersede's own callers do below.
			if isUniqueViolation(err, stageRunsPlanAttemptConstraint) || isUniqueViolation(err, stageRunsAttemptConstraint) {
				continue
			}
			return StageRun{}, err
		}
		return StageRun{}, fmt.Errorf("%w: %s/%s %s/%s", ErrTooManyAttemptCollisions, in.ProjectKey, in.JiraKey, in.Command, in.Stage)
	}
	for range maxAttemptRetries {
		run, err := s.insertStageRunAndSupersede(ctx, in)
		if err == nil {
			return run, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return StageRun{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, in.ProjectKey, in.ChangeName)
		}
		if isUniqueViolation(err, stageRunsAttemptConstraint) {
			continue
		}
		return StageRun{}, fmt.Errorf("store: begin stage %s/%s for %s/%s: %w", in.Command, in.Stage, in.ProjectKey, in.ChangeName, err)
	}
	return StageRun{}, fmt.Errorf("%w: %s/%s %s/%s", ErrTooManyAttemptCollisions, in.ProjectKey, in.ChangeName, in.Command, in.Stage)
}

// insertStageRunAndSupersede inserts one stage run and closes what its
// begin mark supersedes, as one transaction: either both effects land or
// neither does (design.md's begin-supersedes-open-runs). A separate call
// after the insert would leave a gap in which a crash or a lost
// connection closes the insert without the supersede, or the reverse --
// either way leaving the session with two runs open, the exact state
// this rule exists to eliminate. The insert's own retry loop (BeginStage)
// still works unchanged: a losing attempt's transaction rolls back on
// the unique-violation error before Commit is ever called, so a retried
// insertStageRunAndSupersede call starts the whole transaction,
// supersede included, fresh.
//
// The insert's session_id is computed inside the same INSERT ... SELECT
// as the attempt number: the caller-supplied SessionID ($5) wins when
// given, otherwise this looks for a session already bound to the same
// session_token by an earlier run (KAN-172, task 4b's "a mark arriving
// with an already-bound token is bound at write time, doing no
// resolution work at all") -- one run's own token is shared, unchanged,
// by every mark that run makes (design.md's "one token per session, not
// one per mark"), so a second or later mark for a run whose token the
// harvester has already resolved gets its session_id at insert time and
// never enters the unresolved-session-token pool at all. A session_token
// of NULL naturally matches no row in the subquery, so no separate NULL
// guard is needed.
//
// The supersede UPDATE that follows closes every still-open run sharing
// this run's own session_token that started no later than it. It matches
// on session_token, never session_id: a session's marks are sequential,
// so a begin is proof that whatever that session had open before it is
// over, and session_id is bound after the fact (KAN-172) -- routinely
// NULL at begin time, so matching on it would silently do nothing on
// exactly the marks that need this rule. As with the insert's own
// subquery above, a NULL session_token matches no row through SQL's `=`,
// so a run recorded without one is never touched, and a begin mark
// carrying no token closes nothing either. A run of the session's token is
// closed only when it carries this begin's own /flow-interactive request, or
// both carry none: two executors in flight on one change work different
// requests, and one's begin is no proof the other's stage is over.
// A run of the token whose request has already ended is closed too, whatever
// this begin's request: the session has moved on to a new stage, so that
// run's end mark was dropped, and the request's end is the latest instant
// it can have run to. It ends at the earlier of the request's end and this
// begin (never before its own start). A request's end itself closes nothing:
// a stage's own end mark may still follow it. A run with no
// request is not touched by that rule, and neither is one of an open request. The
// change's auto-opened placeholder is closed whatever its request.
//
// ended_at is set to this run's own started_at, not now(): it is the
// truthful boundary (the superseded stage ended no later than the moment
// this one began) and it leaves the two windows non-overlapping, unlike
// SweepAbandoned's now() fallback, which is the sweeper's best guess at a
// stale run's end rather than a known instant.
//
// The started_at <= guard exists for a begin mark that reaches the store
// later than it was first issued: it carries its original, older start
// instant, and without the guard it would close a run that
// genuinely started after it -- the live stage the session is actually
// in, the same class of damage this rule exists to stop.
//
// The outcome is "superseded", not "abandoned": abandoned means the
// daemon closed a run because its session went silent, and folding a
// dropped end mark into that outcome would corrupt a caller's count of
// genuinely silent runs. A superseded run is neither rework nor silence --
// its own next mark is exactly what discovered it was still open.
//
// Atomicity is not serialisability (design.md's
// supersede-serialised-per-session): under READ COMMITTED, the pool's
// default, two of these transactions racing for the same session token
// can each fail to see the other's still-uncommitted insert when their
// own supersede UPDATE runs, so neither closes the other and both stay
// open -- two sessions' executors beginning at once on one token produce
// exactly this. The first statement this
// transaction runs, when the mark carries a token, is
// pg_advisory_xact_lock(stageRunSupersedeLockNamespace, hashtext(token)):
// every begin for one session token is thereby fully serialised against
// every other, so the second to acquire the lock always sees the first's
// already-committed row. The lock is transaction-scoped, so it releases
// on commit or rollback with no unlock call to forget -- unlike
// migrations.go's pg_advisory_lock, which is session-scoped and
// explicitly unlocked, because that lock spans more than one statement
// across the whole migration run. A mark with no token supersedes nothing
// and has nothing to serialise against, so it takes no lock and never
// queues behind an unrelated session's.
//
// The two-argument form, not pg_advisory_xact_lock(hashtext(token))
// alone, is deliberate (fix round 5, finding F17): Postgres keeps a
// two-argument advisory lock's (key1, key2) pair in a keyspace entirely
// separate from a single-argument lock's key, never comparing one form
// against the other. migrations.go's pg_advisory_lock(migrationsLockKey)
// takes a single-bigint key in that other keyspace; using the
// single-argument form here with an arbitrary hashtext(token) key could
// in principle land on that same key (or any other single-bigint key this
// database ever takes) by chance collision. The two-argument form, keyed
// on stageRunSupersedeLockNamespace, makes the collision impossible
// outright rather than merely unlikely.
func (s *Store) insertStageRunAndSupersede(ctx context.Context, in BeginStageInput) (StageRun, error) {
	// An empty-string token is not a token: normalise it to NULL up front,
	// so the lock guard below and the supersede UPDATE's own
	// session_token = $1 match can never disagree about what counts as one
	// (fix round 5, finding F16). SQL `=` matches '' against another
	// empty-string row same as any other value, so a caller passing a
	// non-nil empty string -- taking the lock guard's *in.SessionToken !=
	// "" branch below to skip the lock while the UPDATE still matched --
	// would supersede unserialised, exactly the race the lock exists to
	// close. No shipped path can do this today
	// (validateSessionTokenShape rejects "" on the HTTP path), but the store carries no such invariant of its own, so it is
	// enforced here rather than trusted to every caller.
	if in.SessionToken != nil && *in.SessionToken == "" {
		in.SessionToken = nil
	}

	var (
		run          StageRun
		metrics      []byte
		sessionID    *string
		sessionToken *string
	)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StageRun{}, err
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked -- the same pattern CommitHarvestBatch
	// (harvest.go) already uses. It is also what discards the insert's
	// tentative row on any error path below Commit, including a lost
	// attempt-number race.
	defer func() { _ = tx.Rollback(ctx) }()

	if in.SessionToken != nil {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`,
			int32(stageRunSupersedeLockNamespace), *in.SessionToken); err != nil {
			return StageRun{}, err
		}
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO stage_runs (
			change_id, repo_root, harness, session_id, session_token, command, stage, attempt, started_at, metrics,
			request_n
		)
		SELECT
			c.id, $3, $4,
			COALESCE($5, (
				SELECT sr2.session_id FROM stage_runs sr2
				WHERE sr2.session_token = $6 AND sr2.session_id IS NOT NULL
				LIMIT 1
			)),
			$6, $7, $8,
			COALESCE(
				(SELECT MAX(sr.attempt) FROM stage_runs sr
				 WHERE sr.change_id = c.id AND sr.command = $7 AND sr.stage = $8),
				0
			) + 1,
			$9, '{}'::jsonb, $10
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		RETURNING id, change_id, repo_root, harness, session_id, session_token, command, stage, attempt,
		          started_at, ended_at, outcome, metrics, request_n
	`, in.ProjectKey, in.ChangeName, in.RepoRoot, in.Harness, in.SessionID, in.SessionToken, in.Command, in.Stage, in.StartedAt,
		in.RequestN).
		Scan(
			&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
			&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics, &run.RequestN,
		)
	if err != nil {
		return StageRun{}, err
	}

	// The UPDATE's RETURNING clause reports exactly which open rows it
	// closed (KAN-618): a supersession is a marking slip -- this session
	// opened a stage while an earlier one of its own was still open -- and
	// handing the closed runs back is what lets the daemon warn at write
	// time instead of leaving superseded rows for a deferred pass to
	// explain. Rows are collected and closed before Commit, as pgx
	// requires of a transaction that still holds an open rows handle.
	rows, err := tx.Query(ctx, `
		UPDATE stage_runs sr
		SET ended_at = CASE WHEN sr.request_n IS NOT DISTINCT FROM $5 THEN $2
		                    ELSE GREATEST(sr.started_at, LEAST($2, (
		                      SELECT r.ended_at FROM requests r WHERE r.change_id = sr.change_id AND r.n = sr.request_n))) END,
		    outcome = 'superseded'
		WHERE (sr.session_token = $1 OR (sr.auto_opened AND sr.change_id = $4))
		  AND (sr.request_n IS NOT DISTINCT FROM $5
		       OR sr.session_token = $1 AND EXISTS (
		            SELECT 1 FROM requests r
		            WHERE r.change_id = sr.change_id AND r.n = sr.request_n AND r.ended_at IS NOT NULL))
		  AND sr.ended_at IS NULL
		  AND sr.id <> $3
		  AND sr.started_at <= $2
		RETURNING sr.id, sr.command, sr.stage, sr.attempt
	`, in.SessionToken, run.StartedAt, run.ID, run.ChangeID, in.RequestN)
	if err != nil {
		return StageRun{}, err
	}
	for rows.Next() {
		var closed SupersededRun
		if err := rows.Scan(&closed.ID, &closed.Command, &closed.Stage, &closed.Attempt); err != nil {
			rows.Close()
			return StageRun{}, err
		}
		run.SupersededRuns = append(run.SupersededRuns, closed)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return StageRun{}, err
	}
	rows.Close()

	if err := tx.Commit(ctx); err != nil {
		return StageRun{}, err
	}

	run.SessionID = sessionID
	run.SessionToken = sessionToken
	run.Metrics = metrics
	return run, nil
}

// insertPlanStageRun records a stage run identified by (project_key,
// jira_key) rather than by change. No supersede: a plan session marks one
// stage and its own token is shared with nothing else.
//
// The attempt number is computed inside the same INSERT ... SELECT as the
// resolved change id, exactly as insertStageRunAndSupersede's own comment
// describes for the ordinary path: no separate read-then-insert, so two
// concurrent callers can still compute the same next attempt before either
// commits. When that happens the loser's insert collides with a UNIQUE
// constraint and BeginStage's plan-session branch retries. Which
// constraint depends on whether this row resolves to an existing change at
// insert time (resolved_change.id below):
//   - unattached (resolved_change.id IS NULL): the attempt series is per
//     (project_key, jira_key, command, stage), enforced by the partial
//     index stage_runs_plan_attempt_key (0023_plan_sessions.sql) --
//     stage_runs_attempt_key's own UNIQUE (change_id, command, stage,
//     attempt) never fires here, since Postgres treats every NULL
//     change_id as distinct from every other.
//   - attached at insert (resolved_change.id IS NOT NULL): the attempt
//     series is per (change_id, command, stage), the same series
//     insertStageRunAndSupersede computes and stage_runs_attempt_key
//     enforces -- so a plan session attaching to a change that also has
//     ordinary stage runs still gets a collision-free attempt number
//     against that same series, not a separate one.
//
// resolved_change is a CTE containing exactly one row whose id is NULL
// when no change carries this jira_issue yet, rather than a bare subquery
// in the FROM clause: a bare correlated subquery returning zero rows would
// make the whole INSERT ... SELECT produce zero rows too, silently
// dropping the insert instead of recording an unattached plan session.
func (s *Store) insertPlanStageRun(ctx context.Context, in BeginStageInput) (StageRun, error) {
	if in.SessionToken != nil && *in.SessionToken == "" {
		in.SessionToken = nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StageRun{}, fmt.Errorf("store: begin plan session: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := ensureProject(ctx, tx, in.ProjectKey, in.MainCheckoutPath); err != nil {
		return StageRun{}, err
	}

	var (
		run          StageRun
		metrics      []byte
		sessionID    *string
		sessionToken *string
	)
	err = tx.QueryRow(ctx, `
		WITH resolved_change AS (
			SELECT (
				SELECT c.id FROM changes c
				WHERE c.project_key = $1 AND c.jira_issue = $2
				ORDER BY c.updated_at DESC LIMIT 1
			) AS id
		)
		INSERT INTO stage_runs (
			change_id, project_key, jira_key, repo_root, harness, session_id, session_token,
			command, stage, attempt, started_at, metrics
		)
		SELECT
			resolved_change.id,
			$1, $2, $3, $4, $5, $6, $7, $8,
			COALESCE(
				(SELECT MAX(sr.attempt) FROM stage_runs sr
				 WHERE sr.command = $7 AND sr.stage = $8
				   AND (
				     sr.change_id = resolved_change.id
				     OR (resolved_change.id IS NULL AND sr.project_key = $1 AND sr.jira_key = $2)
				   )
				),
				0
			) + 1,
			$9, '{}'::jsonb
		FROM resolved_change
		RETURNING id, COALESCE(change_id, 0), repo_root, harness, session_id, session_token, command, stage, attempt,
		          started_at, ended_at, outcome, metrics
	`, in.ProjectKey, in.JiraKey, in.RepoRoot, in.Harness, in.SessionID, in.SessionToken, in.Command, in.Stage, in.StartedAt).
		Scan(
			&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
			&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics,
		)
	if err != nil {
		return StageRun{}, fmt.Errorf("store: begin plan session %s/%s: %w", in.ProjectKey, in.JiraKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return StageRun{}, fmt.Errorf("store: begin plan session: commit: %w", err)
	}
	run.SessionID = sessionID
	run.SessionToken = sessionToken
	run.Metrics = metrics
	return run, nil
}

// isUniqueViolation reports whether err is a Postgres unique-violation on
// the named constraint. An empty constraint matches any unique violation.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return constraint == "" || pgErr.ConstraintName == constraint
}

// EndStage records the end of a stage run: its end instant and outcome.
// Metrics are not touched here -- MergeMetrics is the only path that writes
// them, whether called before or after EndStage, so the harvester's token
// keys and this call's outcome keys never race to overwrite each other.
//
// The UPDATE only ever touches a row that is still open, per design.md's
// end-mark-cannot-resurrect: a run insertStageRunAndSupersede has already
// closed -- or that an earlier EndStage call already closed -- must not be
// reopened, or have its outcome silently replaced, by a call that
// resolved the row before that close landed. A row matching stageRunID
// that is already closed is a distinct condition from no such row
// existing at all, so when the guarded UPDATE affects nothing, a
// follow-up read (run only on that path, never on the ordinary success
// path) tells the two apart: ErrStageRunAlreadyClosed for a row that
// exists but is closed, ErrStageRunNotFound for no row at all.
// ApplyEndStageMark (internal/api) translates the former into the
// definitive refusal it already returns for the latter's own caller-facing
// case, ErrNoOpenStageRun.
func (s *Store) EndStage(ctx context.Context, stageRunID int64, endedAt time.Time, outcome string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs SET ended_at = $2, outcome = $3 WHERE id = $1 AND ended_at IS NULL
	`, stageRunID, endedAt, outcome)
	if err != nil {
		return fmt.Errorf("store: end stage %d: %w", stageRunID, err)
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stage_runs WHERE id = $1)`, stageRunID).Scan(&exists); err != nil {
			return fmt.Errorf("store: end stage %d: check existence: %w", stageRunID, err)
		}
		if exists {
			return fmt.Errorf("%w: %d", ErrStageRunAlreadyClosed, stageRunID)
		}
		return fmt.Errorf("%w: %d", ErrStageRunNotFound, stageRunID)
	}
	return nil
}

// RestampStageOutcome replaces a closed stage run's outcome, leaving its
// ended_at as it is -- the repair for a stage run closed under the wrong
// outcome (`flowd restamp-stage`). An empty outcome is refused; an open run
// is refused and left open, and an unknown id returns ErrStageRunNotFound.
func (s *Store) RestampStageOutcome(ctx context.Context, stageRunID int64, outcome string) error {
	if outcome == "" {
		return fmt.Errorf("store: restamp stage %d: empty outcome", stageRunID)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs SET outcome = $2 WHERE id = $1 AND ended_at IS NOT NULL
	`, stageRunID, outcome)
	if err != nil {
		return fmt.Errorf("store: restamp stage %d: %w", stageRunID, err)
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stage_runs WHERE id = $1)`, stageRunID).Scan(&exists); err != nil {
			return fmt.Errorf("store: restamp stage %d: check existence: %w", stageRunID, err)
		}
		if exists {
			return fmt.Errorf("store: restamp stage %d: the run is still open", stageRunID)
		}
		return fmt.Errorf("%w: %d", ErrStageRunNotFound, stageRunID)
	}
	return nil
}

// MergeMetrics merges patch into a stage run's metrics bag and never
// replaces it. The merge is recursive (jsonb_deep_merge, defined in
// 0003_stage_runs.sql), not a top-level JSONB concatenation: the bag is
// nested -- every token figure lives under one "tokens" object -- so a
// shallow `metrics || patch` would replace "tokens" wholesale on any write
// that touches it, discarding sibling keys an earlier, unrelated write
// already recorded there. With the recursive merge, a key already stored
// but absent from patch is left untouched at every level, not just the
// top one, and a key present in both -- at any depth -- takes patch's
// value; only a non-object value ever replaces what was there. This is how
// the harvester's token keys and a stage-end mark's outcome keys, or two
// separate token sub-keys written by different calls, coexist in the same
// bag without either call erasing what the other wrote. The merge runs as
// one atomic UPDATE, so no caller has to read the bag first to avoid
// clobbering a sibling it doesn't know about -- doing so in Go would
// reintroduce the same lost-update race BeginStage's attempt allocation
// was written to avoid.
//
// An explicit JSON null in patch overwrites the key with null rather than
// deleting it -- null is a non-object value, so it follows the same
// replace rule as any other scalar. This is deliberately not RFC 7396
// JSON Merge Patch semantics, where null means "delete this key": there is
// no delete operation here at all, only merge. Returns ErrNilMetricsPatch
// if patch itself is nil (Go nil, not the JSON literal null).
//
// Unlike EndStage, this UPDATE carries no `ended_at IS NULL` guard, and
// that omission is deliberate rather than an oversight matching EndStage's:
// a metrics patch is additive telemetry about work that really happened,
// so landing it on a run that has since closed -- superseded or otherwise
// -- still records the truth, where refusing it would discard measured
// usage for no benefit. Only the fields that say whether a run's window is
// open (ended_at, outcome) need the guard; a run's metrics never do.
func (s *Store) MergeMetrics(ctx context.Context, stageRunID int64, patch json.RawMessage) error {
	if patch == nil {
		return ErrNilMetricsPatch
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs SET metrics = jsonb_deep_merge(metrics, $2::jsonb) WHERE id = $1
	`, stageRunID, patch)
	if err != nil {
		return fmt.Errorf("store: merge metrics for stage run %d: %w", stageRunID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrStageRunNotFound, stageRunID)
	}
	return nil
}

// GetStageRun returns the stage run recorded under id.
func (s *Store) GetStageRun(ctx context.Context, id int64) (StageRun, error) {
	var (
		run          StageRun
		metrics      []byte
		sessionID    *string
		sessionToken *string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, COALESCE(change_id, 0), repo_root, harness, session_id, session_token, command, stage, attempt,
		       started_at, ended_at, outcome, metrics, auto_opened, request_n
		FROM stage_runs
		WHERE id = $1
	`, id).Scan(
		&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
		&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics, &run.AutoOpened, &run.RequestN,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StageRun{}, fmt.Errorf("%w: %d", ErrStageRunNotFound, id)
		}
		return StageRun{}, fmt.Errorf("store: get stage run %d: %w", id, err)
	}
	run.SessionID = sessionID
	run.SessionToken = sessionToken
	run.Metrics = metrics
	return run, nil
}

// QueryStageRuns returns the page of stage runs matching q -- its
// filters, free-text search, sort and page -- against the fixed allowlist
// in query.go, along with the total count of matching rows (ignoring q's
// page). Every stage run is joined to its owning change, so a filter,
// sort or search term naming one of the change's own fields (project,
// name, state, branch, jira_issue, planning_effort, review_panel_roster,
// pr_url, updated_at, updated_by) resolves against that join, exactly as
// it would against QueryChanges. A field query.go's allowlist does not
// recognise rejects the request with ErrUnknownField before any query
// runs.
//
// The count and the page are read inside one transaction, opened with
// queryTxOptions() -- see its doc comment, and QueryChanges', for why
// REPEATABLE READ is load-bearing here and why the 40001 serialization
// failure that isolation level can raise cannot occur on this read-only
// transaction.
func (s *Store) QueryStageRuns(ctx context.Context, q Query) ([]StageRun, int, error) {
	where, whereArgs, order, orderArgs, err := q.buildClauses(stageRunQueryable)
	if err != nil {
		return nil, 0, err
	}

	tx, err := s.pool.BeginTx(ctx, queryTxOptions())
	if err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: begin: %w", err)
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked.
	defer func() { _ = tx.Rollback(ctx) }()

	var total int
	countSQL := "SELECT COUNT(*) FROM stage_runs sr LEFT JOIN changes c ON c.id = sr.change_id " + where
	if err := tx.QueryRow(ctx, countSQL, whereArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: count: %w", err)
	}

	args := append(append([]any{}, whereArgs...), orderArgs...)
	limitClause := ""
	if !q.unlimited() {
		limit, offset := q.limit(), q.offset()
		args = append(args, limit, offset)
		limitClause = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(whereArgs)+len(orderArgs)+1, len(whereArgs)+len(orderArgs)+2)
	}

	sqlText := fmt.Sprintf(`
		SELECT `+stageRunSelect+`
		FROM stage_runs sr
		LEFT JOIN changes c ON c.id = sr.change_id
		%s
		%s
		%s
	`, where, order, limitClause)

	rows, err := tx.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: %w", err)
	}
	defer rows.Close()

	out, err := scanStageRuns(rows)
	if err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: commit: %w", err)
	}

	return out, total, nil
}

// StageCompleted reports whether any stage run of the named stage for the
// (projectKey, change) pair has ended with the completed outcome. The
// self-review bundle reads it to tell a records-source loss from a panel
// that never ran: a change whose review-panel stage demonstrably completed
// while the store holds no dispatch rows for it has lost those rows, not
// skipped its panel (KAN-621). The outcome value is stages.OutcomeCompleted,
// the same constant `flow stage end` writes -- one spelling, or a writer
// and a reader could drift apart and silence this predicate (F5).
//
// An unknown (projectKey, change) pair is (false, nil), not
// ErrChangeNotFound: no stage run of any stage can have completed for a
// change the store has never heard of, so false is the honest answer and
// the bundle's caller treats every change alike. A real read failure is
// wrapped and returned.
func (s *Store) StageCompleted(ctx context.Context, projectKey, change, stage string) (bool, error) {
	var completed bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM stage_runs sr
			JOIN changes c ON c.id = sr.change_id
			WHERE c.project_key = $1 AND c.name = $2 AND sr.stage = $3 AND sr.outcome = $4
		)
	`, projectKey, change, stage, stages.OutcomeCompleted).Scan(&completed)
	if err != nil {
		return false, fmt.Errorf("store: stage completed for %s/%s stage %q: %w", projectKey, change, stage, err)
	}
	return completed, nil
}

// UnresolvedSessionTokens returns every stage run id and its session_token
// for which session_id has not yet been bound (KAN-172, task 2; reworked
// per-run rather than per-mark in task 4b). It is the harvester's sole
// read path onto the correlator task 1 introduced -- exactly the rows
// stage_runs_unresolved_session_token (migration 0008) indexes, so this
// query costs nothing proportional to the table's full size.
//
// A run whose session_token is NULL (predates the column, or was marked
// by a harness build that never sent one) is not returned: there is
// nothing here for a harvest cycle to look for. Nor is a run whose token
// insertStageRunAndSupersede already resolved at insert time (KAN-172,
// task 4b) -- its session_id was never NULL to begin with, so it never
// enters this pool at all, regardless of how many other runs share its
// token.
func (s *Store) UnresolvedSessionTokens(ctx context.Context) (map[int64]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, session_token FROM stage_runs
		WHERE session_token IS NOT NULL AND session_id IS NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("store: unresolved session tokens: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]string)
	for rows.Next() {
		var (
			id           int64
			sessionToken string
		)
		if err := rows.Scan(&id, &sessionToken); err != nil {
			return nil, fmt.Errorf("store: unresolved session tokens: scan: %w", err)
		}
		out[id] = sessionToken
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: unresolved session tokens: %w", err)
	}
	return out, nil
}

// BindSession sets session_id to sessionID on every stage run carrying
// sessionToken that has not already been bound -- not just the one stage
// run whose mark first revealed the token to the harvester (KAN-172, task
// 4b's "a resolving token binds every run carrying it, not just the one
// that revealed it" -- the whole economy of moving from one correlator per
// mark to one per session). The UPDATE's own WHERE session_id IS NULL is
// what makes binding one-way per row: a run that already carries a
// session_id -- bound by an earlier cycle, resolved at insert time
// (insertStageRunAndSupersede's own doc comment), or (in principle) by a
// concurrent harvester -- is left untouched rather than overwritten. This
// is the same "let the database detect and report the race, don't
// check-then-act in Go" shape BeginStage's attempt allocation already
// uses.
//
// bound reports how many rows this call actually updated. Zero, with no
// error, is not a failure: every run carrying the token may already have
// been bound (by an earlier cycle, or because every later mark for that
// run resolved its session_id at insert time and never needed this path
// at all) -- there is nothing left to retry.
func (s *Store) BindSession(ctx context.Context, sessionToken string, sessionID string) (bound int64, err error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs SET session_id = $2 WHERE session_token = $1 AND session_id IS NULL
	`, sessionToken, sessionID)
	if err != nil {
		return 0, fmt.Errorf("store: bind session for session token: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SweepAbandoned closes every stage run that is still open (no end mark)
// and whose change has gone silent: the latest of the run's own started_at,
// every other stage run of the same change's started_at and ended_at, and
// the change's dispatches' started_at and ended_at is before silentBefore.
// A stage that began long ago but whose change is still dispatching
// subagents or starting and ending sibling stages is live and is left open.
// A run with no change has no activity to consult and falls back to its own
// started_at. It sets outcome to "abandoned" and ended_at to the earliest
// start of another stage run of the same change that began after this one --
// the stage ended no later than that -- or, when none did, to now; it
// returns how many rows it closed. Ending at now regardless overlapped the
// change's later stages (kan-1024's self-review).
//
// An abandoned stage is a statistic worth having, not an error to
// suppress: the outcome column records it exactly like any other outcome,
// available to whichever aggregation later wants to read it.
func (s *Store) SweepAbandoned(ctx context.Context, silentBefore time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs
		SET ended_at = COALESCE(`+nextStageStart+`, now()), outcome = 'abandoned'
		WHERE ended_at IS NULL AND GREATEST(
			started_at,
			(SELECT max(GREATEST(s3.started_at, s3.ended_at)) FROM stage_runs s3
				WHERE s3.change_id = stage_runs.change_id AND s3.id <> stage_runs.id),
			(SELECT max(GREATEST(d.started_at, d.ended_at)) FROM dispatches d
				WHERE d.change_id = stage_runs.change_id)
		) < $1
	`, silentBefore)
	if err != nil {
		return 0, fmt.Errorf("store: sweep abandoned stages: %w", err)
	}
	return tag.RowsAffected(), nil
}

// nextStageStart is the earliest started_at of another stage run of the
// same change that began after the stage_runs row in scope; NULL when none
// did, or when the row has no change.
const nextStageStart = `(SELECT min(s2.started_at) FROM stage_runs s2
		WHERE s2.change_id = stage_runs.change_id AND s2.id <> stage_runs.id
		AND s2.started_at > stage_runs.started_at)`

// ClipAbandonedStageRuns applies SweepAbandoned's bound to rows already
// abandoned: an ended_at past the next stage's start is moved back to it.
// It returns how many rows it changed -- the repair for rows the sweep
// wrote before the bound existed.
func (s *Store) ClipAbandonedStageRuns(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE stage_runs SET ended_at = `+nextStageStart+`
		WHERE outcome = 'abandoned' AND `+nextStageStart+` < ended_at
	`)
	if err != nil {
		return 0, fmt.Errorf("store: clip abandoned stages: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RetokenStageRun sets a stage run's session_token -- the repair for a row
// begun under a placeholder token (kan-1029's self-review: rows 17078 and
// 17079 carry `mf-k1029-PLACEHOLDER`). An unknown id is ErrStageRunNotFound.
func (s *Store) RetokenStageRun(ctx context.Context, id int64, sessionToken string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE stage_runs SET session_token = $2 WHERE id = $1`, id, sessionToken)
	if err != nil {
		return fmt.Errorf("store: retoken stage run %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrStageRunNotFound, id)
	}
	return nil
}

// stageRunSelect is the column list scanStageRuns scans, over stage_runs sr
// LEFT JOIN changes c.
const stageRunSelect = `sr.id, COALESCE(sr.change_id, 0), sr.repo_root, sr.harness, sr.session_id, sr.session_token, sr.command, sr.stage,
		       sr.attempt, sr.started_at, sr.ended_at, sr.outcome, sr.metrics, sr.auto_opened, sr.request_n,
		       sr.transcript_path, sr.time_split, c.name, ` + projectKeyExpr

// scanStageRuns scans rows selecting stageRunSelect.
func scanStageRuns(rows pgx.Rows) ([]StageRun, error) {
	var out []StageRun
	for rows.Next() {
		var (
			run          StageRun
			metrics      []byte
			sessionID    *string
			sessionToken *string
			changeName   *string
			projectKey   *string
			timeSplit    []byte
		)
		if err := rows.Scan(
			&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
			&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics, &run.AutoOpened, &run.RequestN,
			&run.TranscriptPath, &timeSplit, &changeName, &projectKey,
		); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		run.SessionID = sessionID
		run.SessionToken = sessionToken
		run.ChangeName = changeName
		run.ProjectKey = projectKey
		run.Metrics = metrics
		run.TimeSplit = storedSplit(timeSplit)
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
