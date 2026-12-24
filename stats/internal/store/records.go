package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
)

// ErrFindingNotFound is returned by SetFindingStatus when the change holds
// no finding under the given ref. It is typed so internal/api can answer
// 404 rather than letting a caller's typo surface as a 500 -- the
// distinction between "you asked for something that isn't there" and "this
// server is broken".
var ErrFindingNotFound = errors.New("store: finding not found")

// ErrDeferredNotMinor is returned by SetFindingStatus when a `deferred
// <reason>` status is set against a finding whose severity is not Minor.
// design.md's `deferred <reason>` section: a Critical or Important finding is
// always fixed, never deferred, so the store -- not just the CLI's
// validator, which cannot see a finding's severity -- refuses the write
// here rather than storing a status the finding is not allowed to carry.
var ErrDeferredNotMinor = errors.New("store: deferred status is Minor-only")

// ErrFindingLinkInvalid is returned by UpsertFinding when a finding's
// lineage carries a link the change cannot honour: a supersedes or
// regression-of ref the change holds no finding under, or a finding
// linked to itself. It is typed for the same reason ErrFindingNotFound is
// -- internal/api answers 400 on it, so a mistyped ref is a definitive
// CLI refusal rather than an outage -- and it names the offending ref, because a refusal that
// did not say which hop was bad would send the caller back to the same
// guesswork this column exists to end.
var ErrFindingLinkInvalid = errors.New("store: finding lineage link is invalid")

// ErrWithdrawnReasonMissing is returned by SetFindingStatus and
// UpsertFinding when a status is the bare word `withdrawn` -- no reason
// after it, or only whitespace. A finding leaves the board only
// into `fixed` or `withdrawn <reason>`, and a reasonless withdrawal is the
// silent drop the contract forbids: the CLI's validateFindingStatus refuses
// the same shape, but every HTTP write lands here, not in the validator, so the store refuses it too rather than storing a
// status the next pass cannot audit. The reason rides inside the status
// text itself -- no new column -- exactly as the CLI judges it.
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

// ErrAgentIDInvalid is returned by RecordDispatch and EndDispatch when a
// non-empty agent id is a placeholder word or a malformed shape -- refused
// at write time rather than stored. The refusal exists because
// the daemon stamps a launch identifier only onto a row whose agent_id is
// still empty (StampDispatchAgent), so a placeholder a dispatcher typed
// before the launch -- an `-agent-id pending` -- would sit on the
// row forever, block the real identifier from ever being stamped, and
// leave the dispatch's attribution to the interval rule alone. It is
// typed so internal/api answers 400, the same caller-mistake treatment
// ErrFindingLinkInvalid gets.
var ErrAgentIDInvalid = errors.New("store: invalid agent id")

// ErrDispatchEndsBeforeStart is returned by EndDispatch when the end
// precedes the row's start by more than the start's own second -- a
// same-second end is stored as the start instead.
var ErrDispatchEndsBeforeStart = errors.New("store: dispatch ends before its start")

// agentIDPlaceholders is the closed set of stand-in words a dispatcher
// types when it does not hold the harness's identifier yet. Every word
// claims "an id is coming" or "there is no id" -- which the wire shape
// already says with an absent value (records.Dispatch.AgentID's doc
// comment), so such a word carries no information and never names a real
// identifier. Matched case-insensitively by validateAgentID; the set is
// closed deliberately, the same way Cause's vocabulary is, so a future
// stand-in word is added here by a change that names it rather than
// invented ad hoc by a caller.
var agentIDPlaceholders = []string{
	"pending", "placeholder", "none", "unknown", "tbd", "todo",
	"null", "nil", "n/a", "temp", "temporary",
}

// validateAgentID applies the one shape rule the dispatcher-typed paths
// enforce: an absent agent id is ordinary (a harness may expose none), but
// a present one is either a placeholder word or a plausible harness identifier, never
// anything else. The plausible-id test is a charset, not a pattern: every
// identifier this pipeline has observed -- `agent_<uuid>`, Claude Code's
// bare launch hex -- is ASCII letters,
// digits and the `-` `_` `.` separators, and the harvester
// matches the column by exact equality, so whitespace, punctuation or
// non-ASCII could never match a window and can only be a typo or a
// stand-in.
//
// StampDispatchAgent deliberately does not call this: it stores verbatim
// what a harness transcript itself carried (its own doc comment records
// why), and both harness shapes above pass this charset anyway -- the
// refusal is aimed at the dispatcher-typed paths the placeholder
// rode in on.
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

// ErrTooManyDispatchSeqCollisions is returned by RecordDispatch when it
// could not allocate a seq after retrying past every concurrent collision
// it was willing to absorb -- contention so extreme that the caller, not
// the store, should decide what to do next. It is never returned for an
// ordinary single collision, which RecordDispatch resolves itself by
// retrying. It is a separate sentinel from ErrTooManyAttemptCollisions
// rather than a reuse of it: the two name different allocations on
// different tables, and a caller shown "allocating a stage run" for a
// dispatch write would be sent looking in the wrong place.
var ErrTooManyDispatchSeqCollisions = errors.New("store: too many concurrent collisions allocating a dispatch seq")

// dispatchesSeqConstraint is the name given, explicitly, to the
// UNIQUE (change_id, seq) constraint in 0001_schema.sql.
// RecordDispatch checks for this exact constraint name rather than for any
// unique violation, so it never mistakes an unrelated conflict for the seq
// race it knows how to retry -- the same reasoning
// stageRunsAttemptConstraint carries.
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

// findingsSupersedesFK and findingsSupersedesNotSelfCheck are the names
// given, explicitly, to the supersedes foreign key and the self-link CHECK
// in 0001_schema.sql. UpsertFinding checks for these exact
// constraint names when it translates a foreign-key or CHECK violation into
// ErrFindingLinkInvalid, so it can name the ref that hop carried -- the same
// constraint-name-is-contract reasoning findingsRefConstraint records. Both
// are constants, not literals at the switch: a migration renaming a
// constraint then fails here as a wrong-name mismatch the tests catch,
// never as a silently unmatched case that surfaces as a 500.
const (
	findingsSupersedesFK           = "findings_supersedes_fk"
	findingsSupersedesNotSelfCheck = "findings_supersedes_not_self"
)

// decisionsSessionConstraint is the name given, explicitly, to the
// UNIQUE (change_id, session_token) constraint in 0001_schema.sql.
// RecordDecision names it in its ON CONFLICT clause for the same reason
// findingsRefConstraint is named rather than left as a column list: a
// replayed write reaches the row a run already recorded instead of being
// refused or silently matching some other unique index over the same
// columns.
const decisionsSessionConstraint = "decisions_session_key"

// ErrInvalidDecision is returned by RecordDecision when the session token
// is empty or the decision body is not valid JSON -- the store-level
// counterpart to api.ErrInvalidRecord, declared here rather than reused
// from internal/api because internal/store imports nothing above it in the
// dependency graph.
var ErrInvalidDecision = errors.New("store: invalid decision")

// maxDispatchSeqRetries bounds how many times RecordDispatch retries after
// losing a seq or attempt race before giving up with ErrTooManyDispatchSeqCollisions.
// It is set well above any concurrency the pipeline actually produces (a
// review panel dispatches three slots at once; the store's own concurrency
// test fires sixteen), on the same reasoning maxAttemptRetries records: N
// concurrent writers need at most N-1 retries in the worst case, and this
// bound leaves real margin above that rather than sitting exactly on it.
const maxDispatchSeqRetries = 100

// RecordDispatch records one subagent dispatch for a change and allocates
// its seq -- the dispatch's append order within that change, which is what
// the rendered ledger reads in. The caller's own in.Seq is ignored; the
// allocated value comes back on the returned row.
//
// The row's own id comes back on the returned record. Seq is what a
// rendered record and a finding's DispatchSeq name a dispatch by, but
// MergeDispatchMetrics is keyed by the id, so a caller that has just
// recorded a dispatch can merge the harvester's figures into it without a
// query of its own -- and without internal/store having to grow a
// "look up the id of the row I just wrote" method that exists only because
// the write path declined to say.
//
// The change lookup and the seq allocation happen inside one
// INSERT ... SELECT, not as a read of the current maximum followed by a
// gated insert. Two concurrent callers for the same change can still both
// compute the same next seq before either commits; when that happens the
// loser's insert collides with dispatches_seq_key and RecordDispatch
// retries, recomputing the maximum from what is now committed, rather than
// either caller observing a torn or duplicated position. This is the same
// shape BeginStage's attempt allocation already uses: let the database
// detect the race and report it as a typed, retryable condition, instead of
// a client-side check-then-act.
//
// THE WRITE IS IDEMPOTENT under (change, session token, key, request). A
// lost response is indistinguishable to the caller from a store that was
// never reached, so the caller re-runs the write; a second row would split
// one dispatch's cost in two. A begin while its key's latest attempt is open,
// or from before that attempt's end, is such a replay: it returns the row and
// changes nothing. A begin at or after that end is a restart and gets a row of
// its own, attempt + 1; the earlier attempt keeps its agent, end and cost.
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

// dispatchColumns is the column list every read of a dispatch row selects,
// in the order scanDispatchRow scans them. It is one constant rather than
// two identical lists because the insert and the read used to carry a copy
// each: fifteen columns and fifteen scan targets, twice, where adding a
// sixteenth to one and not the other compiles cleanly and silently reads
// the wrong column into the wrong field.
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

// scanDispatchRow decodes one row of dispatchColumns into a records.Dispatch,
// mapping every nullable column back through derefOrEmpty.
//
// It is shared by insertDispatch, EndDispatch and readDispatches
// deliberately. The insert and the read carried the same fifteen-column
// scan and the same eight derefOrEmpty assignments, and the failure that
// duplication invites is not a compile error: adding a column to one path
// leaves the other reading a row whose shape it no longer matches, or --
// worse -- reading the right shape into the wrong fields. One decode, named
// by one column list, cannot drift from itself.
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
	// effort has no nullIfEmpty treatment: the column is NOT NULL, and the
	// vocabulary's own "default" word IS the absent case -- an absent
	// effort is a known fact, never an unknown one (design.md's
	// Enforcement), so a caller that recorded none is defaulted here
	// rather than left to a SQL DEFAULT the explicit column list would
	// never reach.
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

// EndDispatch closes the dispatch named by in.SessionToken and in.Key,
// writing the three facts that are knowable only at its close: the commit
// it produced, how it ended, and when.
//
// A row whose ended_at is NULL reads as a dispatch still running.
//
// It is idempotent by construction: re-sending it writes the same three
// values onto the same row. A key naming no row is ErrDispatchNotFound
// rather than a silent no-op, which the CLI reports as the store's
// refusal.
//
// agent_id is written only when in.AgentID is non-empty, via
// COALESCE($8, d.agent_id) rather than a plain assignment: `begin` may
// already have recorded a real identifier for this row, and on Claude Code
// the harness reports one only once the dispatch has launched, so `end`
// has to be able to carry it too. A plain `SET agent_id = $8` would clear
// that identifier on every ordinary end call that omits it -- destroying
// the very thing this parameter exists to capture -- since nullIfEmpty
// turns "" into SQL NULL and COALESCE is what lets a NULL argument here
// mean "leave the column as it is" instead of "set it to NULL". Where
// in.AgentID names a different identifier than `begin` already recorded,
// end's value wins: this call has no notion of a conflict, only of
// "supplied" versus "omitted".
//
// cause is the one opposite case, and deliberately so: it exists only
// beside an outcome of `blocked`, so it takes the outcome's own plain
// last-write-wins SET rather than agent_id's COALESCE -- an end that
// records a non-blocked outcome with no cause clears a stale cause, and a
// row never goes on claiming a block its outcome no longer reports.
//
// A closed row keeps its end: a second end -- the run's re-point after an
// autosquash -- updates its commit and outcome only, and a closed row's end
// moves only through a second end (kan-1046 self-review, 1a).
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
	// An end before the start: within the start's own second it is the
	// CLI's whole-second -ended-at truncating a fast end, stored as the
	// start; earlier is refused, whatever the outcome (kan-1024's
	// self-review: row 8281 ended 0.8 s before it began).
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

// UpsertFinding records one review-panel finding, or updates the one
// already recorded under the same ref for the same change, and reports
// which of the two it did. A ref is unique per change, not per round: a
// fix round restating F1 rewrites F1's row, so a change's findings never
// accumulate a second row for one reference.
//
// The created result exists because nothing outside this statement can
// know it. internal/api answers 201 for an insert and 200 for a replace,
// so a caller can tell the round that first raised a finding from a round
// that restated it, and the only place that distinction is observable is
// inside the upsert itself.
//
// It is read from the returned row's xmax. A row this statement genuinely
// inserted carries xmax = 0; a row ON CONFLICT DO UPDATE reached instead
// carries the updating transaction's id, so (xmax = 0) is exactly "the
// insert won". The test is per row and is evaluated as the row is
// written, which is what makes it correct under concurrency.
//
// A lookup of the ref before the insert -- a CTE beside it, or a separate
// SELECT -- is not. Both read the statement's own start snapshot, and
// conflict resolution never re-evaluates it, so every writer racing to be
// the first to record a new ref sees no row and every one of them reports
// created. TestConcurrentUpsertFindingReportsCreatedExactlyOnce is that
// race, and it is not theoretical: twenty concurrent writers reported
// created two to three times each run against a real Postgres, which
// would have the API answer 201 Created repeatedly for one ref -- the
// ambiguity this flag exists to remove.
//
// The conflict is resolved by naming findings_ref_key rather than a column
// list, so the clause fails loudly if that constraint is ever renamed
// instead of quietly matching some other unique index that happens to cover
// the same columns.
//
// dispatch_id is resolved from in.DispatchSeq in the same statement, by a
// scalar subquery over the same change's dispatches. Seq is the only
// identifier a caller has -- the row id is this package's own bookkeeping,
// and internal/api never sees one -- so the translation belongs here
// rather than in a caller that would have to query for it first. A nil
// DispatchSeq, or a seq the change holds no dispatch under, falls back to
// finding_dispatch (0008_dispatch_kind.sql): the latest panel dispatch
// of the change in the finding's round whose slots include its slot, since
// the coordinator recording a panel's findings never sees the
// hook-recorded dispatch's seq. No such dispatch leaves the
// column NULL: a finding no single dispatch raised is a legitimate case,
// and this column records the raising slot where it is known rather than
// refusing the finding where it is not. A restatement that resolves no
// dispatch keeps the link the row already holds.
//
// A status that is the bare word `withdrawn` is refused with
// ErrWithdrawnReasonMissing before the statement runs, the same
// before-the-statement posture the Minor-only rule above takes: a
// reasonless withdrawal is the silent drop the finding-status contract
// forbids, and the raise path must no more land one than the update path
// may rewrite into one.
func (s *Store) UpsertFinding(ctx context.Context, projectKey, change string, in records.Finding) (records.Finding, bool, error) {
	var (
		out         records.Finding
		dispatchSeq *int
		location    *string
		reproducer  *string
		supersedes  *string
		taskID      *string
		created     bool
	)

	// The raise path carries both severity and status in the one row, so
	// the update path's Minor-only rule (SetFindingStatus's ILIKE clause)
	// is checkable here before the statement runs: a deferral raised
	// beside any other severity is refused with the same sentinel the
	// update refuses with, so no row ever carries a Critical the caller
	// called deferred.
	if strings.HasPrefix(in.Status, "deferred") && !severityIsMinor(in.Severity) {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s has severity %s, not Minor", ErrDeferredNotMinor, in.Ref, projectKey, change, in.Severity)
	}
	if withdrawnWithoutReason(in.Status) {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s", ErrWithdrawnReasonMissing, in.Ref, projectKey, change)
	}

	err := s.pool.QueryRow(ctx, `
		INSERT INTO findings (
			change_id, dispatch_id, ref, round, slot, severity, location, note, status, reproducer,
			supersedes, task_id
		)
		SELECT
			c.id,
			COALESCE(
				(SELECT d.id FROM dispatches d WHERE d.change_id = c.id AND d.seq = $4::int),
				finding_dispatch(c.id, $5, $6)),
			$3, $5, $6, $7, $8, $9, $10, $11, $12, $13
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
			supersedes    = EXCLUDED.supersedes,
			task_id       = EXCLUDED.task_id
		RETURNING
			ref,
			(SELECT d.seq FROM dispatches d WHERE d.id = findings.dispatch_id),
			round, slot, severity, location, note, status, reproducer, supersedes,
			task_id, xmax = 0
	`,
		projectKey, change, in.Ref, in.DispatchSeq, in.Round, records.CanonicalSlot(in.Slot), in.Severity,
		nullIfEmpty(in.Location), in.Note, in.Status, nullIfEmpty(in.Reproducer),
		nullIfEmpty(in.Supersedes), nullIfEmpty(in.TaskID),
	).Scan(&out.Ref, &dispatchSeq, &out.Round, &out.Slot, &out.Severity, &location,
		&out.Note, &out.Status, &reproducer, &supersedes, &taskID, &created)
	if err != nil {
		// A lineage link the change cannot honour is the caller's typo,
		// not the store's failure: the FK refuses a ref the change does
		// not hold and the CHECK refuses a self-link, and both are
		// translated here into the typed error naming the offending ref,
		// so the refusal survives to the caller instead of surfacing as a
		// raw Postgres message from a 500.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch {
			case pgErr.Code == "23503" && pgErr.ConstraintName == findingsSupersedesFK:
				return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s supersedes %s, which this change does not hold", ErrFindingLinkInvalid, in.Ref, projectKey, change, in.Supersedes)
			case pgErr.Code == "23514" && pgErr.ConstraintName == findingsSupersedesNotSelfCheck:
				return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s cannot supersede itself", ErrFindingLinkInvalid, in.Ref, projectKey, change)
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Finding{}, false, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Finding{}, false, fmt.Errorf("store: upsert finding %s for %s/%s: %w", in.Ref, projectKey, change, err)
	}

	out.DispatchSeq = dispatchSeq
	out.Location = derefOrEmpty(location)
	out.Reproducer = derefOrEmpty(reproducer)
	out.Supersedes = derefOrEmpty(supersedes)
	out.TaskID = derefOrEmpty(taskID)
	return out, created, nil
}

// SetFindingStatus updates one finding's status, and nothing else -- the
// whole of what a fix round changes about a finding it has resolved. A ref the change holds no finding under is
// ErrFindingNotFound, not a silent no-op, so a caller's typo is reported
// rather than looking like a successful update.
//
// A `deferred <reason>` status carries the extra `AND f.severity ILIKE 'Minor'`
// clause design.md's `deferred <reason>` section requires, so the update
// itself never lands a deferral against a Critical or Important finding.
// Severity is free text a caller writes verbatim (this package's
// Reviewers/Decisions queries already match it case-insensitively), so the
// guard is case-insensitive too -- a lowercase "minor" is still Minor. Zero
// rows affected is ambiguous for that status alone -- the ref may not
// exist, or it may exist at the wrong severity -- so a second, read-only
// SELECT distinguishes the two: a row found is ErrDeferredNotMinor, no row
// is ErrFindingNotFound, the same sentinel every other status's zero-row
// case already returns.
//
// A status that is the bare word `withdrawn` is refused with
// ErrWithdrawnReasonMissing before the statement runs: a
// reasonless withdrawal is the silent drop the finding-status contract
// forbids, and this function -- not the CLI's validator -- is the last
// gate an HTTP write crosses, so the store
// refuses the shape too rather than storing a status the next pass cannot
// audit.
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

// RecordDecision records one run's dynamic decision, or replaces the one
// already recorded under the same session token for the same change --
// exactly UpsertFinding's shape, moved from ref to session token as the key
// design.md's decisions-jsonb-row decision names. The returned bool is
// created, read from the returned row's xmax the same way UpsertFinding
// reads it: a row this statement genuinely inserted carries xmax = 0, and a
// row ON CONFLICT DO UPDATE reached instead carries the updating
// transaction's id.
//
// An unknown (projectKey, change) pair is ErrChangeNotFound. An empty
// SessionToken or a Decision that is not valid JSON is ErrInvalidDecision,
// checked before the statement runs so the store never round-trips to
// Postgres for a write jsonb would reject anyway.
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

// MergeDispatchMetrics merges patch into a dispatch's metrics bag and never
// replaces it, recursively and as one atomic UPDATE rather than a
// caller-side read-modify-write -- see MergeMetrics' doc comment for why a
// stage run's bag needs both, which this column needs for the same reasons.
//
// The merge is jsonb_deep_add (0001_schema.sql), not
// jsonb_deep_merge: structurally the same recursive merge, with the one
// added case that two numbers at the same key sum instead of the second
// replacing the first. That case is the whole difference between a
// dispatch's figures being right and being the last batch's only. This
// column has exactly one writer -- the harvester's agent-file pass
// (internal/harvest, attributeAgentFile) -- and it sends a *batch delta*,
// never a cumulative total, for the same reason CommitHarvestBatch does:
// the harvester reads a transcript incrementally and holds no running
// total anywhere, Postgres being the only place one exists. A dispatch
// long enough to span two harvest cycles -- which is most of them, the
// cycle being far shorter than a subagent's run -- would otherwise end up
// recording only whichever batch landed last. Every non-numeric leaf still
// resolves last-write-wins exactly as it did under jsonb_deep_merge, so a
// descriptor or an outcome key merged into this bag behaves unchanged.
//
// Returns ErrNilMetricsPatch if patch itself is nil (Go nil, not the JSON
// literal null): jsonb_deep_add(metrics, NULL) returns NULL, which this
// column's NOT NULL constraint would reject as a raw Postgres error rather
// than as the caller mistake it is.
//
// Once the merge lands, PriceDispatch reprices the row's own tokens into
// its metrics.cost_usd -- set, never added, so the cost is not a numeric
// leaf any patch carries (decision dispatch-cost-on-row-metrics).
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

// DispatchWindowsForAgent returns every dispatch row recorded with agentID,
// ordered by (started_at, id). One resumed agent shares its agentId
// across several dispatch rows (the conductor and per-task fix rounds do
// exactly that), and the agent-file attribution pass
// (internal/harvest's attributeAgentFileRecords) splits that agent's
// transcript usage among its own rows by this order.
//
// The order is (started_at, id) because seconds-resolution hand-typed
// starts make exact ties ordinary, and an empty agent_id means "not
// reported" and never matches a lookup -- including an empty one, which
// this query's caller can never make, the filter keeping the rule true at
// the store regardless.
//
// It returns harvest.DispatchWindow directly, so *store.Store satisfies
// harvest.AgentWindowSource with no adapter (cmd/flowd asserts harvest.Deps
// at compile time), and internal/harvest keeps importing nothing from
// internal/store.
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

// EndAgentDispatch ends at endedAt every row carrying agentID begun by
// endedAt that is still open, and extends to endedAt every one the
// harvester ended earlier -- an Antigravity subagent's rows, which no hook
// ever ends (harvest.DispatchAgentStamper). It writes ended_at, and outcome
// completed where none is set, by row id and nothing else. ended is
// false, with a nil error, when no row qualifies.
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

// StampLoopDispatchAgent is StampDispatchAgent for a fix-loop row, named
// by its key alone (harvest.AgentLaunch.LoopKey): the loop's begin is
// recorded by the PreToolUse hook, so the transcript carries no session
// token for it. It fills only an empty agent_id, on the latest row
// recorded under key -- check-loop-dispatch refuses a key that already
// ran, so an older row sharing it is a different loop's.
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

// StampSessionDispatchAgent fills an empty agent_id on the latest row
// recorded under key in session sessionID, reporting whether it stamped.
// It is the harvester's keyed stamp: a launch whose Agent-tool description
// opens with its row's key names that row in the launching session, so no
// time pairing is needed. A row already carrying an agent is never touched, and
// neither is an earlier attempt of a restarted key.
//
// A key ending in "-" is a prefix -- a task launch's "task-<ids>-"
// (harvest.launchKey) -- and matches the newest open row whose key starts
// with it: open rows only, the hook's own open-row rule, since a closed
// agentless row is never a launch's.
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

// RunRecord returns one change's whole derived record: its dispatches in
// seq order and its findings in the order the numbers their refs spell,
// which is the order every rendering of the record reads them in.
//
// A change the store has never heard of is ErrChangeNotFound; a change that
// exists and holds no rows is an empty record with no error. The two are
// deliberately distinct, because the render's own report distinguishes them
// -- "the store holds no rows of this kind for this change" is a value, not
// a failure, and it must never be reachable by mistyping a change name.
//
// All five reads share one REPEATABLE READ, read-only transaction
// (queryTxOptions), so a write landing mid-read cannot produce a record
// whose findings reference a dispatch its dispatch list does not contain.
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

// RecordPass records one pass-log entry -- a pass-by-pass metadata line of
// the review panel's record -- against a change. Append-only, exactly the
// guard-log writes' shape: the parent records each fact once as it
// arises. A note identical to one the change already holds for the same
// round is not inserted again: that existing row is returned instead
// (kan-1040, a replayed write doubled a line). An unknown (projectKey, change)
// pair is ErrChangeNotFound, the same sentinel every change-scoped write
// here returns.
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

// readFindings orders findings by the number their refs spell rather than
// by the refs themselves. Lexically, F10 sorts between F1 and F2, so a
// panel that raised ten findings would render its tenth second -- an order
// a reader would take for the order the panel actually worked in. A ref no
// digits can be read out of sorts last (NULLS LAST) and lexically among
// its own kind, so a value this change does not control degrades to a
// stable position instead of failing the cast and taking the whole record
// down with it.
//
// dispatch_id is read back out as the raising dispatch's seq, through a
// LEFT JOIN so a finding no dispatch raised still returns. Seq is the
// identifier the wire shape carries; the row id never leaves this package.
func readFindings(ctx context.Context, tx pgx.Tx, changeID int64) ([]records.Finding, error) {
	m, err := readFindingsOf(ctx, tx, []int64{changeID})
	return m[changeID], err
}

// readFindingsOf reads every listed change's findings in one query, keyed
// by change id, each in readFindings' order.
func readFindingsOf(ctx context.Context, tx pgx.Tx, changeIDs []int64) (map[int64][]records.Finding, error) {
	rows, err := tx.Query(ctx, `
		SELECT f.change_id, f.ref, d.seq, f.round, f.slot, f.severity, f.location, f.note, f.status, f.reproducer,
		       f.supersedes, f.task_id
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
			supersedes  *string
			taskID      *string
		)
		if err := rows.Scan(&changeID, &f.Ref, &dispatchSeq, &f.Round, &f.Slot, &f.Severity, &location,
			&f.Note, &f.Status, &reproducer, &supersedes, &taskID); err != nil {
			return nil, fmt.Errorf("read findings: scan: %w", err)
		}
		f.DispatchSeq = dispatchSeq
		f.Location = derefOrEmpty(location)
		f.Reproducer = derefOrEmpty(reproducer)
		f.Supersedes = derefOrEmpty(supersedes)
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
