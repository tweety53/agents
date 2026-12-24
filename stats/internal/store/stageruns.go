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

// ErrNilMetricsPatch is returned by MergeMetrics for a nil patch, which would
// become SQL NULL and violate metrics' NOT NULL constraint.
var ErrNilMetricsPatch = errors.New("store: metrics patch must not be nil")

// ErrTooManyAttemptCollisions is returned by BeginStage when retries are
// exhausted, never for an ordinary single collision.
var ErrTooManyAttemptCollisions = errors.New("store: too many concurrent attempt collisions allocating a stage run")

// ErrStageRunAlreadyClosed is returned by EndStage for an existing closed row: a
// late end mark never reopens a run or replaces its outcome.
var ErrStageRunAlreadyClosed = errors.New("store: stage run already closed")

// stageRunsAttemptConstraint names UNIQUE (change_id, command, stage, attempt),
// so BeginStage retries only the attempt race, never another violation such as
// stage_runs_repo_root_fk.
const stageRunsAttemptConstraint = "stage_runs_attempt_key"

// maxAttemptRetries bounds BeginStage's retries: N concurrent writers need at
// most N-1, and this is well above TestConcurrentBeginStageDoesNotCollide's 30.
const maxAttemptRetries = 100

// SupersededRun identifies one still-open stage run a begin mark closed
// as "superseded" (insertStageRunAndSupersede). BeginStage reports these
// so the marking slip a supersession records -- this session opened a
// stage while an earlier one of its own was still open -- is visible at
// write time, not only to a later reader of the ledger.
type SupersededRun struct {
	ID      int64
	Command string
	Stage   string
	Attempt int
}

// stageRunSupersedeLockNamespace is the first key of the two-argument advisory
// lock serialising begins per session token. The two-argument keyspace can never
// collide with single-bigint keys such as migrationsLockKey.
const stageRunSupersedeLockNamespace = 185_004

// StageRun is one recorded attempt at one stage of one command, for one
// change. A nil RepoRoot means the stage belongs to the change as a whole,
// never "unknown repository" -- the same absence-is-not-a-value rule the
// metrics bag follows.
type StageRun struct {
	ID int64
	// ChangeID is 0 for a plan session not yet attached to a change
	// (0001_schema.sql).
	ChangeID int64
	RepoRoot *string
	Harness  string
	// ChangeName and ProjectKey are the owning change's identity, read by
	// QueryStageRuns through its changes join; a run of no change still reports its
	// project. Both are nil from reads that do not join (GetStageRun).
	ChangeName *string
	ProjectKey *string
	SessionID  *string
	// SessionToken is the unique correlator `stage begin` wrote, kept after SessionID
	// binds (binding is one-way). Nil means the run predates the column or the
	// harness sent none.
	SessionToken *string
	Command      string
	Stage        string
	Attempt      int
	StartedAt    time.Time
	EndedAt      *time.Time
	Outcome      *string
	Metrics      json.RawMessage
	// RequestN is the /flow-interactive request this run worked on
	// (0001_schema.sql), nil for a run of no request.
	RequestN *int
	// TranscriptPath is the run's transcript link, read by stageRunSelect
	// only; nil where none was stored.
	TranscriptPath *string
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
	// RepoRoot is set when this stage ran inside one repository of a
	// multi-repository change, and left nil when it belongs to the change
	// as a whole.
	RepoRoot  *string
	Harness   string
	SessionID *string
	// SessionToken is the literal correlator to persist alongside the run,
	// so a later harvest cycle can find it in a transcript and bind
	// SessionID. Whether it is required at all is an
	// application-layer decision (internal/api and cmd/flow both enforce
	// it); the store persists whatever it is given, nil included.
	SessionToken *string
	Command      string
	Stage        string
	StartedAt    time.Time
	// RequestN tags the run with the /flow-interactive request it works on
	//; nil for every other run. Whether a command may carry one
	// is an application-layer decision; the store persists what it is given.
	RequestN *int
}

// BeginStage records a stage run's start, allocating its attempt for (change,
// command, stage) so a re-run never overwrites, and marks as "superseded" the
// open runs of its session token and request. The attempt is computed inside one
// INSERT ... SELECT; a concurrent collision on the unique constraint is retried.
func (s *Store) BeginStage(ctx context.Context, in BeginStageInput) (StageRun, error) {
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

// insertStageRunAndSupersede inserts one run and closes what it supersedes in one
// transaction. session_id is the caller's, else one already bound to the token.
// Supersede rules:
//   - Match on session_token, never session_id (bound later, often NULL); a NULL
//     token matches and closes nothing.
//   - Close only runs started no later than this one (a late mark must not close
//     the live stage), with the same request, or both none.
//   - A run whose request has ended is closed too, ending at the earlier of that
//     end and this begin, never before its start. Runs with no request or an
//     open one are untouched; a request's end alone closes nothing.
//   - Otherwise ended_at is this run's started_at; outcome is "superseded", not
//     "abandoned", which means a silent session.
//
// Under READ COMMITTED racing begins miss each other's inserts, so the first
// statement takes a transaction-scoped two-argument advisory lock on the token
// (stageRunSupersedeLockNamespace, so it cannot collide with other lock keys).
func (s *Store) insertStageRunAndSupersede(ctx context.Context, in BeginStageInput) (StageRun, error) {
	// Normalise "" to NULL: otherwise the lock would be skipped while the supersede
	// UPDATE still matched other empty tokens, unserialised.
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
	// The deferred rollback discards the tentative row on any error path, a lost
	// attempt race included; after Commit it is a no-op.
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

	// RETURNING hands back the closed runs so the daemon can warn at write time.
	// Rows must be drained and closed before Commit.
	rows, err := tx.Query(ctx, `
		UPDATE stage_runs sr
		SET ended_at = CASE WHEN sr.request_n IS NOT DISTINCT FROM $4 THEN $2
		                    ELSE GREATEST(sr.started_at, LEAST($2, (
		                      SELECT r.ended_at FROM requests r WHERE r.change_id = sr.change_id AND r.n = sr.request_n))) END,
		    outcome = 'superseded'
		WHERE sr.session_token = $1
		  AND (sr.request_n IS NOT DISTINCT FROM $4
		       OR EXISTS (
		            SELECT 1 FROM requests r
		            WHERE r.change_id = sr.change_id AND r.n = sr.request_n AND r.ended_at IS NOT NULL))
		  AND sr.ended_at IS NULL
		  AND sr.id <> $3
		  AND sr.started_at <= $2
		RETURNING sr.id, sr.command, sr.stage, sr.attempt
	`, in.SessionToken, run.StartedAt, run.ID, in.RequestN)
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

// isUniqueViolation reports whether err is a Postgres unique-violation on
// the named constraint. An empty constraint matches any unique violation.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return constraint == "" || pgErr.ConstraintName == constraint
}

// EndStage records a run's end and outcome; only MergeMetrics writes metrics.
// It updates open rows only, so a closed run is never reopened or re-outcomed.
// When nothing is updated a follow-up read distinguishes
// ErrStageRunAlreadyClosed from ErrStageRunNotFound.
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

// MergeMetrics merges patch into a run's metrics with jsonb_deep_merge, one
// atomic UPDATE: sibling keys at every depth survive, and patch wins on shared
// keys. A JSON null overwrites rather than deletes (not RFC 7396). A nil patch is
// ErrNilMetricsPatch. No `ended_at IS NULL` guard, deliberately: late telemetry
// about a closed run is still true.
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
		       started_at, ended_at, outcome, metrics, request_n
		FROM stage_runs
		WHERE id = $1
	`, id).Scan(
		&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
		&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics, &run.RequestN,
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

// QueryStageRuns returns the page matching f, ordered by start then id
// (descending when f.Newest), with the total matching count, read in one
// transaction. An unpaged query (Limit 0) skips the count.
func (s *Store) QueryStageRuns(ctx context.Context, f StageRunFilter) ([]StageRun, int, error) {
	where, args := f.where()

	tx, err := s.pool.BeginTx(ctx, queryTxOptions())
	if err != nil {
		return nil, 0, fmt.Errorf("store: query stage runs: begin: %w", err)
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked.
	defer func() { _ = tx.Rollback(ctx) }()

	total := -1
	page := ""
	if f.Limit > 0 {
		countSQL := "SELECT COUNT(*) FROM stage_runs sr LEFT JOIN changes c ON c.id = sr.change_id " + where
		if err := tx.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("store: query stage runs: count: %w", err)
		}
		args = append(args, f.Limit, max(f.Offset, 0))
		page = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}

	order := "ORDER BY sr.started_at, sr.id"
	if f.Newest {
		order = "ORDER BY sr.started_at DESC, sr.id DESC"
	}
	rows, err := tx.Query(ctx, `
		SELECT `+stageRunSelect+`
		FROM stage_runs sr
		LEFT JOIN changes c ON c.id = sr.change_id
		`+where+`
		`+order+`
		`+page, args...)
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
	if total < 0 {
		total = len(out)
	}
	return out, total, nil
}

// StageCompleted reports whether any run of stage for the change ended completed;
// the self-review bundle uses it to tell lost records from a panel that never
// ran. It must match stages.OutcomeCompleted, which `flow stage end` writes. An
// unknown change is (false, nil).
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

// SweepAbandoned marks "abandoned" every open run whose change has been silent
// since silentBefore: the run's start and every stage run and dispatch instant of
// the change are older. It ends at the next later-started run's start, else now,
// so it does not overlap later stages. A run with no change uses its own start.
// It returns how many rows it closed.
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

// stageRunSelect is the column list scanStageRuns scans, over stage_runs sr
// LEFT JOIN changes c.
const stageRunSelect = `sr.id, COALESCE(sr.change_id, 0), sr.repo_root, sr.harness, sr.session_id, sr.session_token, sr.command, sr.stage,
		       sr.attempt, sr.started_at, sr.ended_at, sr.outcome, sr.metrics, sr.request_n,
		       sr.transcript_path, c.name, ` + projectKeyExpr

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
		)
		if err := rows.Scan(
			&run.ID, &run.ChangeID, &run.RepoRoot, &run.Harness, &sessionID, &sessionToken, &run.Command, &run.Stage,
			&run.Attempt, &run.StartedAt, &run.EndedAt, &run.Outcome, &metrics, &run.RequestN,
			&run.TranscriptPath, &changeName, &projectKey,
		); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		run.SessionID = sessionID
		run.SessionToken = sessionToken
		run.ChangeName = changeName
		run.ProjectKey = projectKey
		run.Metrics = metrics
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
