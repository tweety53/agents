package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
)

// ErrFindingNotFound is returned by SetFindingStatus when the change holds
// no finding under the given ref. It is typed so internal/api can answer
// 404 rather than letting a caller's typo surface as a 500 -- the
// distinction between "you asked for something that isn't there" and "this
// server is broken".
var ErrFindingNotFound = errors.New("store: finding not found")

// ErrDeferredNotMinor refuses a `deferred <reason>` status on a non-Minor
// finding: Critical and Important are always fixed. The store enforces it because
// the CLI cannot see a finding's severity.
var ErrDeferredNotMinor = errors.New("store: deferred status is Minor-only")

// ErrWithdrawnReasonMissing refuses a `withdrawn` status with no reason: a
// reasonless withdrawal is a silent drop. HTTP writes bypass the CLI validator,
// so the store refuses it too.
var ErrWithdrawnReasonMissing = errors.New("store: withdrawn status carries no reason")

// withdrawnWithoutReason reports whether status is the bare word
// `withdrawn` -- a prefix match whose remainder, whitespace-trimmed, is
// empty. A value like `withdrawnfoo` carries text and stays the CLI's
// spacing rule to refuse; the store's line is the missing reason, and the
// guards' open-finding predicates draw it in the same place.
func withdrawnWithoutReason(status string) bool {
	rest, ok := strings.CutPrefix(status, "withdrawn")
	if !ok {
		return false
	}
	return strings.TrimSpace(rest) == ""
}

// ErrDispatchNotFound is returned by MergeDispatchMetrics when no dispatch
// exists under the given id, and by EndDispatch when the change holds no
// dispatch under the given session token and key.
var ErrDispatchNotFound = errors.New("store: dispatch not found")

// ErrNoOpenStage is returned by RecordDispatch when the change has no open
// stage run the dispatch may link to.
var ErrNoOpenStage = errors.New("store: no open stage run")

// ErrAgentIDInvalid refuses a placeholder or malformed agent id at write time:
// StampDispatchAgent fills only an empty agent_id, so a placeholder would block
// the real one forever. internal/api answers 400.
var ErrAgentIDInvalid = errors.New("store: invalid agent id")

// ErrDispatchEndsBeforeStart is returned by EndDispatch when the end
// precedes the row's start by more than the start's own second -- a
// same-second end is stored as the start instead.
var ErrDispatchEndsBeforeStart = errors.New("store: dispatch ends before its start")

// agentIDPlaceholders is the closed set of stand-in words for an id the
// dispatcher does not hold yet, matched case-insensitively.
var agentIDPlaceholders = []string{
	"pending", "placeholder", "none", "unknown", "tbd", "todo",
	"null", "nil", "n/a", "temp", "temporary",
}

// validateAgentID accepts an empty id, else refuses placeholder words and any
// character outside ASCII letters, digits, `-`, `_`, `.`: the harvester matches
// the column by exact equality. StampDispatchAgent deliberately skips this,
// storing verbatim what a harness transcript carried.
func validateAgentID(agentID string) error {
	if agentID == "" {
		return nil
	}
	for _, word := range agentIDPlaceholders {
		if strings.EqualFold(agentID, word) {
			return fmt.Errorf("%w: %q is a placeholder word, never a harness id -- omit -agent-id and let the daemon stamp the launch identifier", ErrAgentIDInvalid, agentID)
		}
	}
	for _, r := range agentID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
		default:
			return fmt.Errorf("%w: %q carries %q, which no harness id shape records -- ids are ASCII letters, digits and '-' '_' '.'", ErrAgentIDInvalid, agentID, string(r))
		}
	}
	return nil
}

// ErrTooManyDispatchSeqCollisions is returned by RecordDispatch when retries are
// exhausted, never for an ordinary single collision.
var ErrTooManyDispatchSeqCollisions = errors.New("store: too many concurrent collisions allocating a dispatch seq")

// dispatchesSeqConstraint names UNIQUE (change_id, seq) in 0001_schema.sql, so
// RecordDispatch retries only the seq race, never an unrelated conflict.
const dispatchesSeqConstraint = "dispatches_seq_key"

// dispatchesKeyConstraint is the name of the UNIQUE NULLS NOT DISTINCT
// (change_id, session_token, dispatch_key, request, attempt) constraint
// (0008_dispatch_kind.sql). RecordDispatch retries on it: of two begins
// racing for one attempt, the loser replays the winner's row.
const dispatchesKeyConstraint = "dispatches_key_key"

// findingsRefConstraint is the name given, explicitly, to the
// UNIQUE (change_id, ref) constraint in 0001_schema.sql. UpsertFinding
// names it in its ON CONFLICT clause, so a fix round updates the existing
// row rather than being refused, and the record of a change's findings
// never accumulates a second row for one ref.
const findingsRefConstraint = "findings_ref_key"

// decisionsSessionConstraint names UNIQUE (change_id, session_token), which
// RecordDecision's ON CONFLICT targets so a replayed write reaches its row.
const decisionsSessionConstraint = "decisions_session_key"

// ErrInvalidDecision is returned by RecordDecision when the session token
// is empty or the decision body is not valid JSON -- the store-level
// counterpart to api.ErrInvalidRecord, declared here rather than reused
// from internal/api because internal/store imports nothing above it in the
// dependency graph.
var ErrInvalidDecision = errors.New("store: invalid decision")

// maxDispatchSeqRetries bounds RecordDispatch's retries: N concurrent writers
// need at most N-1, and real concurrency is far below this.
const maxDispatchSeqRetries = 100

// RecordDispatch records one dispatch and allocates its seq, the change's append
// order (in.Seq is ignored); the returned row carries the id that
// MergeDispatchMetrics is keyed by. Seq is allocated inside one INSERT ... SELECT
// and a concurrent collision on dispatches_seq_key is retried.
// The write is idempotent under (change, session token, key, request): a begin
// while the key's latest attempt is open, or dated before its end, returns that
// row unchanged; one at or after the end is a restart, attempt + 1.
func (s *Store) RecordDispatch(ctx context.Context, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	if err := validateAgentID(in.AgentID); err != nil {
		return records.Dispatch{}, fmt.Errorf("store: record dispatch for %s/%s: %w", projectKey, change, err)
	}
	for range maxDispatchSeqRetries {
		out, err := s.recordDispatchTx(ctx, projectKey, change, in)
		if err == nil {
			return out, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Dispatch{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		if isUniqueViolation(err, dispatchesSeqConstraint) || isUniqueViolation(err, dispatchesKeyConstraint) {
			continue
		}
		return records.Dispatch{}, fmt.Errorf("store: record dispatch for %s/%s: %w", projectKey, change, err)
	}
	return records.Dispatch{}, fmt.Errorf("%w: %s/%s", ErrTooManyDispatchSeqCollisions, projectKey, change)
}

// dispatchColumns is the one column list for dispatch reads, in scanDispatchRow's
// order.
const dispatchColumns = `id, seq, stage_run_id, task_id, role, slot, model, commit_sha, outcome,
	          cause, session_token, started_at, ended_at, metrics, agent_id, dispatch_key,
	          effort, request, retimed, kind, round, part, attempt`

// qualifiedDispatchColumns is dispatchColumns with every name qualified by
// alias, for the one statement that needs it -- an UPDATE ... FROM, where
// an unqualified `id` is ambiguous across the two tables in scope.
func qualifiedDispatchColumns(alias string) string {
	cols := strings.Split(dispatchColumns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// prefixScanner scans a row's leading column into first, then the rest
// through the wrapped scanner's caller -- a batch read's change_id ahead
// of a shared column list.
type prefixScanner struct {
	row   pgx.Row
	first any
}

func (p prefixScanner) Scan(dest ...any) error {
	return p.row.Scan(append([]any{p.first}, dest...)...)
}

// scanDispatchRow decodes one row of dispatchColumns, the one decode shared by
// insertDispatch, EndDispatch and readDispatches.
func scanDispatchRow(row pgx.Row) (records.Dispatch, error) {
	var (
		d            records.Dispatch
		agentID      *string
		taskID       *string
		slot         *string
		commitSHA    *string
		outcome      *string
		cause        *string
		sessionToken *string
		dispatchKey  *string
		bag          []byte
		retimed      []byte
		part         *string
	)
	if err := row.Scan(
		&d.ID, &d.Seq, &d.StageRunID, &taskID, &d.Role, &slot, &d.Model, &commitSHA, &outcome,
		&cause, &sessionToken, &d.StartedAt, &d.EndedAt, &bag, &agentID, &dispatchKey,
		&d.Effort, &d.Request, &retimed, &d.Kind, &d.Round, &part, &d.Attempt,
	); err != nil {
		return records.Dispatch{}, err
	}
	if retimed != nil {
		d.Retimed = &records.Retime{}
		if err := json.Unmarshal(retimed, d.Retimed); err != nil {
			return records.Dispatch{}, fmt.Errorf("dispatch %d: retimed: %w", d.ID, err)
		}
	}
	d.AgentID = derefOrEmpty(agentID)
	d.TaskID = derefOrEmpty(taskID)
	d.Slot = derefOrEmpty(slot)
	d.Part = derefOrEmpty(part)
	d.CommitSHA = derefOrEmpty(commitSHA)
	d.Outcome = derefOrEmpty(outcome)
	d.Cause = derefOrEmpty(cause)
	d.SessionToken = derefOrEmpty(sessionToken)
	d.Key = derefOrEmpty(dispatchKey)
	d.Metrics = bag
	return d, nil
}

// recordDispatchTx returns the row in replays, or inserts in as its key's next
// attempt, linked to an open stage run (dispatchLink); with none open it
// refuses with ErrNoOpenStage.
func (s *Store) recordDispatchTx(ctx context.Context, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.Dispatch{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A begin naming no request replays the key's latest row while it is
	// open, carries no request, or the begin would leave it closed (a
	// replay), rather than opening a request-less one beside it; a closed
	// row of a request is never reopened this way.
	if in.Request == nil && in.Key != "" {
		if err := tx.QueryRow(ctx, `
			SELECT d.request FROM dispatches d JOIN changes c ON c.id = d.change_id
			WHERE c.project_key = $1 AND c.name = $2 AND d.session_token = $3 AND d.dispatch_key = $4
			  AND (d.ended_at IS NULL OR d.request IS NULL OR $5 < d.ended_at)
			  AND d.started_at = (SELECT max(l.started_at) FROM dispatches l
			    WHERE l.change_id = d.change_id AND l.session_token = d.session_token AND l.dispatch_key = d.dispatch_key)
			ORDER BY d.id DESC LIMIT 1`,
			projectKey, change, nullIfEmpty(in.SessionToken), in.Key, in.StartedAt).Scan(&in.Request); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return records.Dispatch{}, err
		}
	}
	latest, err := scanDispatchRow(tx.QueryRow(ctx, `
		SELECT `+qualifiedDispatchColumns("d")+` FROM dispatches d JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND d.session_token IS NOT DISTINCT FROM $3
		  AND d.dispatch_key IS NOT DISTINCT FROM $4 AND d.request IS NOT DISTINCT FROM $5
		ORDER BY d.attempt DESC LIMIT 1`,
		projectKey, change, nullIfEmpty(in.SessionToken), nullIfEmpty(in.Key), in.Request))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return records.Dispatch{}, err
	}
	if err == nil && (latest.EndedAt == nil || in.StartedAt.Before(*latest.EndedAt)) {
		return latest, nil
	}
	in.Attempt = latest.Attempt + 1
	if err := tx.QueryRow(ctx, dispatchLink, projectKey, change, nullIfEmpty(in.SessionToken), in.Request).Scan(&in.StageRunID); err != nil {
		return records.Dispatch{}, err
	}
	if in.StageRunID == nil {
		return records.Dispatch{}, noOpenStage(change, in)
	}
	out, err := insertDispatch(ctx, tx, projectKey, change, in)
	if err != nil {
		return records.Dispatch{}, err
	}
	return out, tx.Commit(ctx)
}

// dispatchLink reads the open stage run a begin links to, NULL when none. A
// begin of request $4 takes one of that request's runs, else a request-less
// one, never another request's; a begin of no request takes any. Among those
// the same session token wins, then the latest start.
const dispatchLink = `
	SELECT (
		SELECT sr.id FROM stage_runs sr
		WHERE sr.change_id = c.id AND sr.ended_at IS NULL
		  AND ($4::int IS NULL OR sr.request_n IS NULL OR sr.request_n = $4)
		ORDER BY (sr.request_n = $4) IS TRUE DESC, (sr.session_token = $3) IS TRUE DESC, sr.started_at DESC, sr.id DESC
		LIMIT 1
	)
	FROM changes c WHERE c.project_key = $1 AND c.name = $2`

// noOpenStage is ErrNoOpenStage with the command that opens the stage a
// dispatch of in's key usually runs in.
func noOpenStage(change string, in records.Dispatch) error {
	stage := "<stage>"
	if key, err := records.ParseKey(in.Role, in.Key); err == nil {
		stage = key.Stage
	}
	command, request := "/flow", ""
	if in.Request != nil {
		command, request = "/flow-interactive", fmt.Sprintf(" -request %d", *in.Request)
	}
	return fmt.Errorf("%w for dispatch %q: run `flow stage begin -command '%s' -stage %s%s %s` first, naming another stage if the dispatch belongs to one",
		ErrNoOpenStage, in.Key, command, stage, request, change)
}

func insertDispatch(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	metrics := in.Metrics
	if len(metrics) == 0 {
		metrics = json.RawMessage(`{}`)
	}
	// effort is NOT NULL and "default" is its absent value, so it is defaulted here:
	// the explicit column list never reaches a SQL DEFAULT.
	effort := in.Effort
	if effort == "" {
		effort = "default"
	}

	return scanDispatchRow(q.QueryRow(ctx, `
		INSERT INTO dispatches (
			change_id, stage_run_id, seq, task_id, role, slot, model, commit_sha, outcome,
			session_token, started_at, ended_at, metrics, agent_id, dispatch_key,
			effort, session_id, request, kind, round, part, attempt
		)
		SELECT
			c.id, $3,
			COALESCE((SELECT MAX(d.seq) FROM dispatches d WHERE d.change_id = c.id), 0) + 1,
			$4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15, $16, $17, $18, $19, $20, $21, $22
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		RETURNING `+dispatchColumns+`
	`,
		projectKey, change, in.StageRunID, nullIfEmpty(in.TaskID), in.Role, nullIfEmpty(records.CanonicalSlot(in.Slot)),
		in.Model, nullIfEmpty(in.CommitSHA), nullIfEmpty(in.Outcome), nullIfEmpty(in.SessionToken),
		in.StartedAt, in.EndedAt, metrics, nullIfEmpty(in.AgentID),
		nullIfEmpty(in.Key), effort, nullIfEmpty(in.SessionID), in.Request,
		nullIfEmpty(in.Kind), in.Round, nullIfEmpty(in.Part), in.Attempt,
	))
}

// EndDispatch writes the commit, outcome and end time of the dispatch named by
// in.SessionToken and in.Key; re-sending is idempotent, and an unknown key is
// ErrDispatchNotFound. agent_id uses COALESCE, so an end omitting it keeps
// begin's and a supplied one wins. cause is last-write-wins like outcome, so a
// non-blocked end clears a stale cause. A closed row keeps its end: a second end
// (after an autosquash) updates commit and outcome only.
func (s *Store) EndDispatch(ctx context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	// Judged before the statement, not beside ErrDispatchNotFound below:
	// a placeholder id is the caller's mistake however the lookup lands,
	// and refusing here leaves the row begin wrote untouched -- the
	// window stays open and the daemon's stamp can still fill the
	// identifier.
	if err := validateAgentID(in.AgentID); err != nil {
		return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: %w", in.Key, projectKey, change, err)
	}
	// The row this end closes: the named request's, else one carrying no
	// request, and among its attempts the one whose agent this end names, else
	// the latest. With no request named: the agent's row, else the open one,
	// else the latest.
	var rowID int64
	var startedAt time.Time
	readErr := s.pool.QueryRow(ctx, `
		SELECT d.id, d.started_at
		FROM dispatches d JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2
		  AND d.session_token = $3 AND d.dispatch_key = $4
		  AND ($5::int IS NULL OR d.request = $5 OR d.request IS NULL OR d.agent_id = $6::text)
		  AND (d.agent_id = $6::text OR NOT EXISTS (
		    SELECT 1 FROM dispatches l
		    WHERE l.change_id = d.change_id AND l.session_token = d.session_token AND l.dispatch_key = d.dispatch_key
		      AND l.request IS NOT DISTINCT FROM d.request AND l.attempt > d.attempt))
		ORDER BY COALESCE(d.request = $5, false) DESC, COALESCE(d.agent_id = $6::text, false) DESC, d.ended_at IS NULL DESC, d.started_at DESC, d.id DESC
		LIMIT 1`,
		projectKey, change, in.SessionToken, in.Key, in.Request, nullIfEmpty(in.AgentID)).Scan(&rowID, &startedAt)
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		return records.Dispatch{}, fmt.Errorf("store: end dispatch %q: find row: %w", in.Key, readErr)
	}
	// An end before the start: within the start's second it is the CLI's
	// whole-second -ended-at truncating a fast end, stored as the start; earlier is
	// refused, whatever the outcome.
	if readErr == nil && in.EndedAt.Before(startedAt) {
		if in.EndedAt.Before(startedAt.Truncate(time.Second)) {
			return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q begun %s, ended %s", ErrDispatchEndsBeforeStart, projectKey, change, in.Key, startedAt.UTC().Format(time.RFC3339Nano), in.EndedAt.UTC().Format(time.RFC3339Nano))
		}
		in.EndedAt = startedAt
	}
	// An end naming the row's own agent extends it too: a resumed agent stops
	// again after its first end, which would otherwise keep that stop's instant.
	// GREATEST skips a NULL.
	out, err := scanDispatchRow(s.pool.QueryRow(ctx, `
		UPDATE dispatches d
		SET commit_sha = $5, outcome = $6, ended_at = CASE WHEN $10 THEN $7 WHEN d.agent_id = $8 THEN GREATEST(d.ended_at, $7) ELSE COALESCE(d.ended_at, $7) END, agent_id = COALESCE($8, d.agent_id),
		    cause = $9
		FROM changes c
		WHERE c.id = d.change_id AND c.project_key = $1 AND c.name = $2
		  AND d.session_token = $3 AND d.dispatch_key = $4 AND d.id = $11
		RETURNING `+qualifiedDispatchColumns("d"),
		projectKey, change, in.SessionToken, in.Key,
		nullIfEmpty(in.CommitSHA), nullIfEmpty(in.Outcome), in.EndedAt, nullIfEmpty(in.AgentID),
		nullIfEmpty(in.Cause),
		in.ReEnd, rowID,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", ErrDispatchNotFound, projectKey, change, in.Key)
		}
		return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: %w", in.Key, projectKey, change, err)
	}
	return out, nil
}

// severityIsMinor reports whether a severity word names Minor, the only
// severity a `deferred <reason>` status is legal beside. The match is
// case-insensitive because severity is free text a caller writes verbatim
// and every severity comparison this package's queries make is
// case-insensitive (ILIKE), so a lowercase "minor" is still Minor here.
func severityIsMinor(severity string) bool {
	return strings.EqualFold(severity, "minor")
}

// UpsertFinding records one finding or updates the row under the same ref (unique
// per change, not per round) and reports whether it created it.
// created comes from the returned row's xmax = 0: a lookup before the insert
// reads a stale snapshot and lets every racing writer report created. The
// conflict names findings_ref_key so a renamed constraint fails loudly.
// dispatch_id resolves from in.DispatchSeq, else finding_dispatch (the latest
// panel dispatch in the finding's round holding its slot), else NULL; a
// restatement resolving none keeps the existing link.
// A reasonless `withdrawn` is ErrWithdrawnReasonMissing.
func (s *Store) UpsertFinding(ctx context.Context, projectKey, change string, in records.Finding) (records.Finding, bool, error) {
	var (
		out         records.Finding
		dispatchSeq *int
		location    *string
		reproducer  *string
		taskID      *string
		created     bool
	)

	// The raise path carries severity and status together, so the Minor-only rule is
	// checked here, with the sentinel SetFindingStatus returns.
	if strings.HasPrefix(in.Status, "deferred") && !severityIsMinor(in.Severity) {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s has severity %s, not Minor", ErrDeferredNotMinor, in.Ref, projectKey, change, in.Severity)
	}
	if withdrawnWithoutReason(in.Status) {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s", ErrWithdrawnReasonMissing, in.Ref, projectKey, change)
	}

	err := s.pool.QueryRow(ctx, `
		INSERT INTO findings (
			change_id, dispatch_id, ref, round, slot, severity, location, note, status, reproducer,
			task_id
		)
		SELECT
			c.id,
			COALESCE(
				(SELECT d.id FROM dispatches d WHERE d.change_id = c.id AND d.seq = $4::int),
				finding_dispatch(c.id, $5, $6)),
			$3, $5, $6, $7, $8, $9, $10, $11, $12
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		ON CONFLICT ON CONSTRAINT `+findingsRefConstraint+` DO UPDATE SET
			dispatch_id   = COALESCE(EXCLUDED.dispatch_id, findings.dispatch_id),
			round         = EXCLUDED.round,
			slot          = EXCLUDED.slot,
			severity      = EXCLUDED.severity,
			location      = EXCLUDED.location,
			note          = EXCLUDED.note,
			status        = EXCLUDED.status,
			reproducer    = EXCLUDED.reproducer,
			task_id       = EXCLUDED.task_id
		RETURNING
			ref,
			(SELECT d.seq FROM dispatches d WHERE d.id = findings.dispatch_id),
			round, slot, severity, location, note, status, reproducer,
			task_id, xmax = 0
	`,
		projectKey, change, in.Ref, in.DispatchSeq, in.Round, records.CanonicalSlot(in.Slot), in.Severity,
		nullIfEmpty(in.Location), in.Note, in.Status, nullIfEmpty(in.Reproducer),
		nullIfEmpty(in.TaskID),
	).Scan(&out.Ref, &dispatchSeq, &out.Round, &out.Slot, &out.Severity, &location,
		&out.Note, &out.Status, &reproducer, &taskID, &created)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Finding{}, false, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Finding{}, false, fmt.Errorf("store: upsert finding %s for %s/%s: %w", in.Ref, projectKey, change, err)
	}

	out.DispatchSeq = dispatchSeq
	out.Location = derefOrEmpty(location)
	out.Reproducer = derefOrEmpty(reproducer)
	out.TaskID = derefOrEmpty(taskID)
	return out, created, nil
}

// SetFindingStatus updates only one finding's status; an unknown ref is
// ErrFindingNotFound. `deferred <reason>` updates only a Minor finding (severity
// is free text, matched case-insensitively); zero rows then needs a second read to
// tell ErrDeferredNotMinor from ErrFindingNotFound. A reasonless `withdrawn` is
// ErrWithdrawnReasonMissing: this is the last gate an HTTP write crosses.
func (s *Store) SetFindingStatus(ctx context.Context, projectKey, change, ref, status string) error {
	deferred := strings.HasPrefix(status, "deferred")

	if withdrawnWithoutReason(status) {
		return fmt.Errorf("%w: %s in %s/%s", ErrWithdrawnReasonMissing, ref, projectKey, change)
	}

	query := `
		UPDATE findings f
		SET status = $4
		FROM changes c
		WHERE c.id = f.change_id AND c.project_key = $1 AND c.name = $2 AND f.ref = $3`
	if deferred {
		query += ` AND f.severity ILIKE 'Minor'`
	}

	tag, err := s.pool.Exec(ctx, query, projectKey, change, ref, status)
	if err != nil {
		return fmt.Errorf("store: set finding %s status for %s/%s: %w", ref, projectKey, change, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}

	if deferred {
		var severity string
		err := s.pool.QueryRow(ctx, `
			SELECT f.severity
			FROM findings f
			JOIN changes c ON c.id = f.change_id
			WHERE c.project_key = $1 AND c.name = $2 AND f.ref = $3
		`, projectKey, change, ref).Scan(&severity)
		switch {
		case err == nil:
			return fmt.Errorf("%w: %s in %s/%s has severity %s, not Minor", ErrDeferredNotMinor, ref, projectKey, change, severity)
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("store: set finding %s status for %s/%s: %w", ref, projectKey, change, err)
		}
	}
	return fmt.Errorf("%w: %s in %s/%s", ErrFindingNotFound, ref, projectKey, change)
}

// RecordDecision records or replaces the decision under (change, session token);
// created is read from xmax as in UpsertFinding. An unknown change is
// ErrChangeNotFound; an empty SessionToken or invalid JSON is ErrInvalidDecision,
// checked before the statement runs.
func (s *Store) RecordDecision(ctx context.Context, projectKey, change string, in records.Decision) (records.Decision, bool, error) {
	if in.SessionToken == "" {
		return records.Decision{}, false, fmt.Errorf("%w: sessionToken is required", ErrInvalidDecision)
	}
	if !json.Valid(in.Decision) {
		return records.Decision{}, false, fmt.Errorf("%w: decision must be valid JSON", ErrInvalidDecision)
	}

	var (
		out     records.Decision
		created bool
		// A zero RecordedAt reads as now(), the instant every `flow record
		// decision` call means; a supplied one is kept (cmd/uitest-seed
		// anchors its fixture on a fixed instant).
		recordedAt *time.Time
	)
	if !in.RecordedAt.IsZero() {
		recordedAt = &in.RecordedAt
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO decisions (change_id, session_token, decision, recorded_at)
		SELECT c.id, $3, $4, COALESCE($5::timestamptz, now())
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		ON CONFLICT ON CONSTRAINT `+decisionsSessionConstraint+` DO UPDATE SET
			decision    = EXCLUDED.decision,
			recorded_at = EXCLUDED.recorded_at
		RETURNING id, session_token, recorded_at, decision, xmax = 0
	`, projectKey, change, in.SessionToken, []byte(in.Decision), recordedAt).
		Scan(&out.ID, &out.SessionToken, &out.RecordedAt, &out.Decision, &created)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Decision{}, false, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Decision{}, false, fmt.Errorf("store: record decision for %s/%s: %w", projectKey, change, err)
	}
	return out, created, nil
}

// ListDecisions reads a change's recorded decisions, newest first -- what
// `flow record decisions -change <name>` reports, and what a resumed run
// reads to recover the roster and model a stopped run already chose.
func (s *Store) ListDecisions(ctx context.Context, projectKey, change string) ([]records.Decision, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.session_token, d.recorded_at, d.decision
		FROM decisions d
		JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2
		ORDER BY d.recorded_at DESC, d.id DESC
	`, projectKey, change)
	if err != nil {
		return nil, fmt.Errorf("store: list decisions for %s/%s: %w", projectKey, change, err)
	}
	defer rows.Close()

	var out []records.Decision
	for rows.Next() {
		var d records.Decision
		if err := rows.Scan(&d.ID, &d.SessionToken, &d.RecordedAt, &d.Decision); err != nil {
			return nil, fmt.Errorf("store: scan decision for %s/%s: %w", projectKey, change, err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list decisions for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// MergeDispatchMetrics merges patch into a dispatch's metrics atomically and
// recursively with jsonb_deep_add: numbers sum, other leaves are last-write-wins.
// The harvester sends batch deltas, so replacing would keep only the last batch.
// A nil patch is ErrNilMetricsPatch. After the merge PriceDispatch sets
// metrics.cost_usd (set, never added, so no patch carries it).
func (s *Store) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	if patch == nil {
		return ErrNilMetricsPatch
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches SET metrics = jsonb_deep_add(metrics, $2::jsonb) WHERE id = $1
	`, dispatchID, patch)
	if err != nil {
		return fmt.Errorf("store: merge metrics for dispatch %d: %w", dispatchID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, dispatchID)
	}
	if err := s.PriceDispatch(ctx, dispatchID); err != nil {
		return fmt.Errorf("store: merge dispatch metrics: price: %w", err)
	}
	return nil
}

// MarkDispatchUnattributed stamps dispatch id with reason, merged by the
// jsonb "||" operator so every sibling key survives, for a harvest give-up.
// A row already carrying tokens is left alone -- its measurement is the
// answer, and a stamp there would only be a stale contradiction.
func (s *Store) MarkDispatchUnattributed(ctx context.Context, id int64, reason string) error {
	patch, err := json.Marshal(map[string]any{"unattributed": map[string]any{"reason": reason}})
	if err != nil {
		return fmt.Errorf("store: marshal unattributed patch for dispatch %d: %w", id, err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE dispatches SET metrics = metrics || $2::jsonb
		WHERE id = $1 AND NOT (metrics ? 'tokens')
	`, id, patch); err != nil {
		return fmt.Errorf("store: mark dispatch %d unattributed: %w", id, err)
	}
	return nil
}

// DispatchWindowsForAgent returns agentID's dispatch rows ordered by
// (started_at, id): a resumed agent spans several rows, and attribution splits
// its usage in this order (second-resolution starts often tie). An empty
// agent_id never matches. It satisfies harvest.AgentWindowSource directly, so
// internal/harvest imports nothing from internal/store.
func (s *Store) DispatchWindowsForAgent(ctx context.Context, agentID string) ([]harvest.DispatchWindow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.started_at, d.ended_at, d.agent_id
		FROM dispatches d
		WHERE d.agent_id = $1 AND d.agent_id <> ''
		ORDER BY d.started_at, d.id
	`, agentID)
	if err != nil {
		return nil, fmt.Errorf("store: dispatch windows for agent %s: %w", agentID, err)
	}
	defer rows.Close()

	var out []harvest.DispatchWindow
	for rows.Next() {
		var scanned *string
		var w harvest.DispatchWindow
		if err := rows.Scan(&w.DispatchID, &w.StartedAt, &w.EndedAt, &scanned); err != nil {
			return nil, fmt.Errorf("store: dispatch windows for agent %s: scan: %w", agentID, err)
		}
		w.AgentID = derefOrEmpty(scanned)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: dispatch windows for agent %s: %w", agentID, err)
	}
	return out, nil
}

// antigravityAgentID matches an Antigravity conversation id, the agent id an
// Antigravity subagent's row carries (a UUID; Claude's ids are bare hex).
const antigravityAgentID = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

// harvesterOwnsEnd is the predicate on a dispatches row d that the
// harvester's ends and reopens may touch: an end nobody set, or one the
// harvester set itself. A hand-set outcome (blocked, failed, ...) stays.
const harvesterOwnsEnd = `COALESCE(d.outcome, 'completed') = 'completed'`

// EndAgentDispatch ends every still-open row of agentID begun by endedAt and
// extends those the harvester ended earlier (Antigravity subagents, which no hook
// ends), setting outcome completed where unset. ended is false, err nil, when no
// row qualifies.
func (s *Store) EndAgentDispatch(ctx context.Context, agentID string, endedAt time.Time) (bool, error) {
	if agentID == "" || agentID == "inline" {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches d SET ended_at = $2, outcome = COALESCE(d.outcome, 'completed')
		WHERE d.agent_id = $1 AND d.started_at <= $2
		  AND (d.ended_at IS NULL OR (d.ended_at < $2 AND `+harvesterOwnsEnd+`))`, agentID, endedAt)
	if err != nil {
		return false, fmt.Errorf("store: end agent dispatch %s: %w", agentID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// ReopenAgentDispatch clears ended_at and outcome on every row carrying
// agentID that began by at and that the harvester ended before it: an
// Antigravity agent that took another model step after its final response
// is running again. A hand-set outcome stays.
func (s *Store) ReopenAgentDispatch(ctx context.Context, agentID string, at time.Time) (bool, error) {
	if agentID == "" || agentID == "inline" {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches d SET ended_at = NULL, outcome = NULL
		WHERE d.agent_id = $1 AND d.started_at <= $2 AND d.ended_at < $2 AND `+harvesterOwnsEnd, agentID, at)
	if err != nil {
		return false, fmt.Errorf("store: reopen agent dispatch %s: %w", agentID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// OpenAgentDispatchIDs lists, in id order, up to limit distinct Antigravity
// agent ids greater than after that open rows carry -- one page of the
// harvester's rotating end sweep.
func (s *Store) OpenAgentDispatchIDs(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT agent_id FROM dispatches
		WHERE ended_at IS NULL AND agent_id > $1 AND agent_id ~ '`+antigravityAgentID+`'
		ORDER BY agent_id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: open agent dispatch ids: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: open agent dispatch ids: %w", err)
	}
	return ids, nil
}

// StampLoopDispatchAgent is StampDispatchAgent for a fix-loop row, found by key
// alone since the hook-recorded begin leaves no session token in the transcript.
// It fills only an empty agent_id on the latest row under key; an older one is a
// different loop's.
func (s *Store) StampLoopDispatchAgent(ctx context.Context, key, agentID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches
		SET agent_id = $2
		WHERE id = (
			SELECT d.id FROM dispatches d
			WHERE d.dispatch_key = $1
			ORDER BY d.started_at DESC, d.id DESC
			LIMIT 1
		) AND COALESCE(agent_id, '') = ''
		  AND NOT EXISTS (SELECT 1 FROM dispatches o WHERE o.change_id = dispatches.change_id AND o.id <> dispatches.id AND o.agent_id = $2)
	`, key, agentID)
	if err != nil {
		return false, fmt.Errorf("store: stamp loop dispatch agent for key %q: %w", key, err)
	}
	return tag.RowsAffected() > 0, nil
}

// StampSessionDispatchAgent fills an empty agent_id on the latest row under key
// in sessionID and reports whether it did; a row with an agent, or an earlier
// attempt, is never touched. A key ending in "-" is a prefix (a task launch's
// "task-<ids>-") matching the newest open row only: a closed agentless row is
// never a launch's.
func (s *Store) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches
		SET agent_id = $3
		WHERE id = (
			SELECT d.id FROM dispatches d
			WHERE d.session_id = $1
			  AND (d.dispatch_key = $2 OR (right($2, 1) = '-' AND starts_with(d.dispatch_key, $2) AND d.ended_at IS NULL))
			  AND COALESCE(d.agent_id, '') = ''
			  AND NOT EXISTS (
			    SELECT 1 FROM dispatches l
			    WHERE l.change_id = d.change_id AND l.session_token IS NOT DISTINCT FROM d.session_token
			      AND l.dispatch_key = d.dispatch_key AND l.request IS NOT DISTINCT FROM d.request AND l.attempt > d.attempt)
			ORDER BY d.started_at DESC, d.id DESC
			LIMIT 1
		)
		  AND NOT EXISTS (SELECT 1 FROM dispatches o WHERE o.change_id = dispatches.change_id AND o.id <> dispatches.id AND o.agent_id = $3)
	`, sessionID, key, agentID)
	if err != nil {
		return false, fmt.Errorf("store: stamp session dispatch agent for key %q: %w", key, err)
	}
	return tag.RowsAffected() > 0, nil
}

// RunRecord returns a change's dispatches in seq order and findings in ref-number
// order. An unknown change is ErrChangeNotFound; an existing one with no rows is
// an empty record. All reads share one REPEATABLE READ transaction, so findings
// never reference a dispatch missing from the list.
func (s *Store) RunRecord(ctx context.Context, projectKey, change string) (records.Run, error) {
	tx, err := s.pool.BeginTx(ctx, queryTxOptions())
	if err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: begin: %w", projectKey, change, err)
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked.
	defer func() { _ = tx.Rollback(ctx) }()

	var changeID int64
	if err := tx.QueryRow(ctx,
		`SELECT id FROM changes WHERE project_key = $1 AND name = $2`, projectKey, change,
	).Scan(&changeID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Run{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: %w", projectKey, change, err)
	}

	dispatches, err := readDispatches(ctx, tx, changeID)
	if err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: %w", projectKey, change, err)
	}
	findings, err := readFindings(ctx, tx, changeID)
	if err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: %w", projectKey, change, err)
	}
	passes, err := readPanelPasses(ctx, tx, changeID)
	if err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: %w", projectKey, change, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: commit: %w", projectKey, change, err)
	}

	return records.Run{Change: change, Dispatches: dispatches, Findings: findings,
		Passes: passes}, nil
}

// RecordPass appends one review-panel pass-log entry. A note identical to one
// already held for the same round returns that row, so a replayed write never
// doubles a line. An unknown change is ErrChangeNotFound.
func (s *Store) RecordPass(ctx context.Context, projectKey, change string, in records.Pass) (records.Pass, error) {
	var out records.Pass
	err := s.pool.QueryRow(ctx, `
		WITH c AS (
			SELECT id FROM changes WHERE project_key = $1 AND name = $2
		), existing AS (
			SELECT p.id, p.round, p.note FROM panel_passes p JOIN c ON p.change_id = c.id
			WHERE p.round = $3 AND p.note = $4
			ORDER BY p.id LIMIT 1
		), ins AS (
			INSERT INTO panel_passes (change_id, round, note)
			SELECT c.id, $3, $4 FROM c
			WHERE NOT EXISTS (SELECT 1 FROM existing)
			RETURNING id, round, note
		)
		SELECT id, round, note FROM existing
		UNION ALL
		SELECT id, round, note FROM ins
	`, projectKey, change, in.Round, in.Note).Scan(&out.ID, &out.Round, &out.Note)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Pass{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Pass{}, fmt.Errorf("store: record pass for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// readPanelPasses reads a change's pass-log entries in (round, id) order,
// inside the caller's transaction -- RunRecord's REPEATABLE READ, so a
// pass recorded mid-read cannot appear in a record whose other rows
// predate it.
func readPanelPasses(ctx context.Context, tx pgx.Tx, changeID int64) ([]records.Pass, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, round, note
		FROM panel_passes
		WHERE change_id = $1
		ORDER BY round, id
	`, changeID)
	if err != nil {
		return nil, fmt.Errorf("read panel passes: %w", err)
	}
	defer rows.Close()

	var out []records.Pass
	for rows.Next() {
		var p records.Pass
		if err := rows.Scan(&p.ID, &p.Round, &p.Note); err != nil {
			return nil, fmt.Errorf("read panel passes: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read panel passes: %w", err)
	}
	return out, nil
}

func readDispatches(ctx context.Context, tx pgx.Tx, changeID int64) ([]records.Dispatch, error) {
	m, err := readDispatchesOf(ctx, tx, []int64{changeID})
	return m[changeID], err
}

// readDispatchesOf reads every listed change's dispatches in one query,
// keyed by change id, each in seq order.
func readDispatchesOf(ctx context.Context, tx pgx.Tx, changeIDs []int64) (map[int64][]records.Dispatch, error) {
	rows, err := tx.Query(ctx, `
		SELECT change_id, `+dispatchColumns+`
		FROM dispatches
		WHERE change_id = ANY($1)
		ORDER BY change_id, seq
	`, changeIDs)
	if err != nil {
		return nil, fmt.Errorf("read dispatches: %w", err)
	}
	defer rows.Close()

	out := map[int64][]records.Dispatch{}
	for rows.Next() {
		var id int64
		d, err := scanDispatchRow(prefixScanner{rows, &id})
		if err != nil {
			return nil, fmt.Errorf("read dispatches: scan: %w", err)
		}
		out[id] = append(out[id], d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read dispatches: %w", err)
	}
	return out, nil
}

// readFindings orders by the number in each ref, since lexical order would put
// the tenth finding second; a ref with no digits sorts last instead of failing
// the cast. dispatch_id is read back as the dispatch's seq through a LEFT JOIN.
func readFindings(ctx context.Context, tx pgx.Tx, changeID int64) ([]records.Finding, error) {
	m, err := readFindingsOf(ctx, tx, []int64{changeID})
	return m[changeID], err
}

// readFindingsOf reads every listed change's findings in one query, keyed
// by change id, each in readFindings' order.
func readFindingsOf(ctx context.Context, tx pgx.Tx, changeIDs []int64) (map[int64][]records.Finding, error) {
	rows, err := tx.Query(ctx, `
		SELECT f.change_id, f.ref, d.seq, f.round, f.slot, f.severity, f.location, f.note, f.status, f.reproducer,
		       f.task_id
		FROM findings f
		LEFT JOIN dispatches d ON d.id = f.dispatch_id
		WHERE f.change_id = ANY($1)
		ORDER BY f.change_id, NULLIF(regexp_replace(f.ref, '\D', '', 'g'), '')::int NULLS LAST, f.ref
	`, changeIDs)
	if err != nil {
		return nil, fmt.Errorf("read findings: %w", err)
	}
	defer rows.Close()

	out := map[int64][]records.Finding{}
	for rows.Next() {
		var (
			changeID    int64
			f           records.Finding
			dispatchSeq *int
			location    *string
			reproducer  *string
			taskID      *string
		)
		if err := rows.Scan(&changeID, &f.Ref, &dispatchSeq, &f.Round, &f.Slot, &f.Severity, &location,
			&f.Note, &f.Status, &reproducer, &taskID); err != nil {
			return nil, fmt.Errorf("read findings: scan: %w", err)
		}
		f.DispatchSeq = dispatchSeq
		f.Location = derefOrEmpty(location)
		f.Reproducer = derefOrEmpty(reproducer)
		f.TaskID = derefOrEmpty(taskID)
		out[changeID] = append(out[changeID], f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read findings: %w", err)
	}
	return out, nil
}

// nullIfEmpty maps an empty string to SQL NULL. The record wire types carry
// their optional fields as plain strings, so "" is how an absent task id,
// slot, commit or location arrives; storing it as NULL keeps absence
// distinct from a recorded empty value in the table itself, which is what a
// query filtering on `task_id IS NULL` depends on.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// derefOrEmpty is nullIfEmpty's inverse on the way out: a NULL column reads
// back as the empty string the wire type omits.
func derefOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
