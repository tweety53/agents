package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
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
// CLI refusal rather than a write that journals for a replay that could
// never succeed -- and it names the offending ref, because a refusal that
// did not say which hop was bad would send the caller back to the same
// guesswork this column exists to end.
var ErrFindingLinkInvalid = errors.New("store: finding lineage link is invalid")

// ErrCategoryNotDeferred is returned by SetFindingStatus and UpsertFinding
// when a non-empty deferral category rides on a status that is not
// `deferred`. The category names the mechanism a finding was deferred for
// (0025_finding_deferral_category.sql), so on any other status it is a
// contradiction rather than a value -- refused here, where this package's
// own cross-column rules live, so neither the route nor a replayed write
// can land one.
var ErrCategoryNotDeferred = errors.New("store: deferral category is deferred-only")

// ErrWithdrawnReasonMissing is returned by SetFindingStatus and
// UpsertFinding when a status is the bare word `withdrawn` -- no reason
// after it, or only whitespace (KAN-791). A finding leaves the board only
// into `fixed` or `withdrawn <reason>`, and a reasonless withdrawal is the
// silent drop the contract forbids: the CLI's validateFindingStatus refuses
// the same shape, but an HTTP write and a journalled replay land here, not
// in the validator, so the store refuses it too rather than storing a
// status the next pass cannot audit. The reason rides inside the status
// text itself -- no new column -- exactly as the CLI judges it.
var ErrWithdrawnReasonMissing = errors.New("store: withdrawn status carries no reason")

// withdrawnWithoutReason reports whether status is the bare word
// `withdrawn` -- a prefix match whose remainder, whitespace-trimmed, is
// empty. A value like `withdrawnfoo` carries text and stays the CLI's
// spacing rule to refuse; the store's line is the missing reason, and the
// guards' open-finding predicates draw it in the same place (KAN-791).
func withdrawnWithoutReason(status string) bool {
	rest, ok := strings.CutPrefix(status, "withdrawn")
	if !ok {
		return false
	}
	return strings.TrimSpace(rest) == ""
}

// ErrFindingPatternInvalid is returned by UpsertFinding when a finding's
// pattern names nothing: a value that normalizes to the empty string --
// punctuation, separators only -- would label an occurrence the registry's
// every query filters by a name it cannot match, so the write is refused
// here rather than landing a row only a hand-written SQL query could find.
var ErrFindingPatternInvalid = errors.New("store: finding pattern normalizes to nothing")

// ErrDispatchNotFound is returned by MergeDispatchMetrics when no dispatch
// exists under the given id, and by EndDispatch when the change holds no
// dispatch under the given session token and key.
var ErrDispatchNotFound = errors.New("store: dispatch not found")

// ErrDispatchEndSuperseded is returned by EndDispatch for a replayed end
// (records.DispatchEnd.JournalledAt) onto a row an end was written to after
// the journal recorded it: applying it would overwrite that end's commit and
// outcome with older ones.
var ErrDispatchEndSuperseded = errors.New("store: dispatch end superseded by a later end")

// ErrAgentIDInvalid is returned by RecordDispatch and EndDispatch when a
// non-empty agent id is a placeholder word or a malformed shape -- refused
// at write time rather than stored (KAN-560). The refusal exists because
// the daemon stamps a launch identifier only onto a row whose agent_id is
// still empty (StampDispatchAgent), so a placeholder a dispatcher typed
// before the launch -- KAN-469's `-agent-id pending` -- would sit on the
// row forever, block the real identifier from ever being stamped, and
// leave the dispatch's attribution to the interval rule alone. It is
// typed so internal/api answers 400 and internal/reconcile retires the
// journalled write, the same caller-mistake treatment
// ErrFindingLinkInvalid gets.
var ErrAgentIDInvalid = errors.New("store: invalid agent id")

// ErrInlineWindowTooShort is returned by EndDispatch when an inline row
// (agent id "inline") with no token report would close under
// minInlineWindow after its begin: a begin and end recorded together,
// after the work, leave the harvester a zero-width window and the work's
// cost unmeasured.
var ErrInlineWindowTooShort = errors.New("store: inline dispatch window too short")

// ErrDispatchEndsBeforeStart is returned by EndDispatch when the end
// precedes the row's start by more than the start's own second -- a
// same-second end is stored as the start instead.
var ErrDispatchEndsBeforeStart = errors.New("store: dispatch ends before its start")

// ErrDispatchWindowTooShort is returned by EndDispatch when a subagent row
// (any agent id but "inline") with no token report, begun on a session whose
// harness is harvested, would close completed under minInlineWindow after
// its begin: a begin and end recorded together after the Agent call returned
// (kan-1013's explore-1 and explore-2) leave the harvester no window to
// credit the subagent's transcript to.
var ErrDispatchWindowTooShort = errors.New("store: subagent dispatch window too short")

// ErrTokensOnHarvestedSession is returned by EndDispatch when an end carries
// a caller token report (-tokens) for a session token begun on a harness
// whose transcript the harvester reads (harvestedHarnesses): the harvester
// credits that row, and the report would replace what it measured.
// Refused on the store's own record, never the caller's environment --
// kan-1026's full-suite-fix-1 row went through with CLAUDE_CODE_SESSION_ID
// unset for one call.
var ErrTokensOnHarvestedSession = errors.New("store: token report refused on a harvested session")

// harvestedHarnesses are the stage-run harnesses whose transcripts the
// daemon's watcher reads (cmd/flowd: the Claude transcript source).
var harvestedHarnesses = []string{"claude-code"}

// ErrInlineCommitMissing is returned by EndDispatch when an inline row on a
// task's implementer key (`task-<ids>-implementer…`) closes completed with no
// commit sha: kan-1003's tasks 10–22 recorded none, so no row could be tied
// to the work it measured.
var ErrInlineCommitMissing = errors.New("store: inline task dispatch closed with no commit")

// ErrInlineBegunAfterCommit is returned by EndDispatch when a row's end
// carries a commit time before the row's begin: the begin was recorded after
// the work it opens (kan-1003: rows opened after their commits read 3–53 s),
// so the harvester's window misses the work entirely. It covers every row,
// inline or not (kan-1083 self-review, F13: row 9825 was not inline at its
// end), and keeps its name for its HTTP and reconcile mappings; its message's
// remedy is flow record dispatch retime with the real instants.
var ErrInlineBegunAfterCommit = errors.New("store: inline dispatch begun after its commit")

// minInlineWindow is the shortest window an inline row may close with.
// One Bash call lands its begin and end milliseconds apart, and that is
// the case the floor exists to refuse; real inline work takes seconds at
// the least -- a cached docs-only verify closed in 7.6 s and was refused
// under the old ten-second floor (kan-960).
const minInlineWindow = 3 * time.Second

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
// enforce: an absent agent id is ordinary (a harness may expose none,
// and `inline` names a same-session dispatch), but a present one is
// either a placeholder word or a plausible harness identifier, never
// anything else. The plausible-id test is a charset, not a pattern: every
// identifier this pipeline has observed -- `agent_<uuid>`, Claude Code's
// bare launch hex, the pipeline's own `inline` -- is ASCII
// letters, digits and the `-` `_` `.` separators, and the harvester
// matches the column by exact equality, so whitespace, punctuation or
// non-ASCII could never match a window and can only be a typo or a
// stand-in.
//
// StampDispatchAgent deliberately does not call this: it stores verbatim
// what a harness transcript itself carried (its own doc comment records
// why), and both harness shapes above pass this charset anyway -- the
// refusal is aimed at the dispatcher-typed paths the KAN-469 placeholder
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

// ErrPlannerKeyOutOfSequence is a /flow planner begin whose plan-<n> key is
// not the next number of its run (session token): a mis-keyed row the
// harvester then credits with another dispatch's tokens (kan-1075
// self-review, F2). A replayed begin of a recorded key is never refused.
var ErrPlannerKeyOutOfSequence = errors.New("store: planner key out of sequence")

// plannerKey matches /flow's planner dispatch keys, plan-<n>.
var plannerKey = regexp.MustCompile(`^plan-([0-9]+)$`)

// checkPlannerKey refuses a planner begin whose plan-<n> key skips the next
// number of its session token's plan-<n> rows; a key already recorded under
// the token passes, so a journal replay and a re-begin stay no-ops.
func checkPlannerKey(ctx context.Context, tx pgx.Tx, projectKey, change string, in records.Dispatch) error {
	m := plannerKey.FindStringSubmatch(in.Key)
	if records.Class(in.Role) != "planner" || m == nil {
		return nil
	}
	var next int
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN bool_or(d.dispatch_key = $4) THEN 0 ELSE count(*) + 1 END
		FROM dispatches d JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND d.session_token = $3
		  AND d.dispatch_key ~ '^plan-[0-9]+$'`,
		projectKey, change, in.SessionToken, in.Key).Scan(&next); err != nil {
		return err
	}
	if next == 0 || m[1] == strconv.Itoa(next) {
		return nil
	}
	return fmt.Errorf("%w: %s/%s key %q under session token %q -- this run's next planner key is plan-%d", ErrPlannerKeyOutOfSequence, projectKey, change, in.Key, in.SessionToken, next)
}

// ErrOperatorKeyReused is an operator-asked begin of an operator-<k> key the
// change already holds under another session token (a restarted session
// reusing a key); ErrOperatorAskedNoRequest is a first operator-asked begin
// naming no /flow-interactive request, so its cost and commits tie to none.
var (
	ErrOperatorKeyReused      = errors.New("store: operator key already held by another session")
	ErrOperatorAskedNoRequest = errors.New("store: operator-asked begin without -request")
)

var operatorKey = regexp.MustCompile(`^operator-([0-9]+)$`)

// checkOperatorAsked refuses an operator-asked begin whose key the change
// holds under another session token, naming the next free operator-<k>, and
// a first begin of a key with no request. A replay or re-begin under the same
// token passes.
func checkOperatorAsked(ctx context.Context, tx pgx.Tx, projectKey, change string, in records.Dispatch) error {
	if records.StoredRole(in.Role, in.Key, in.PolicyRole) != "operator-asked" {
		return nil
	}
	var same, other bool
	var maxK int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(bool_or(d.dispatch_key = $4 AND d.session_token = $3), false),
		       COALESCE(bool_or(d.dispatch_key = $4 AND d.session_token IS DISTINCT FROM $3), false),
		       COALESCE(max(substring(d.dispatch_key from '^operator-([0-9]+)$')::int), 0)
		FROM dispatches d JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2`,
		projectKey, change, in.SessionToken, in.Key).Scan(&same, &other, &maxK); err != nil {
		return err
	}
	switch {
	case same:
		return nil
	case other:
		return fmt.Errorf("%w: %s/%s key %q -- the next free operator key is operator-%d", ErrOperatorKeyReused, projectKey, change, in.Key, maxK+1)
	case in.Request == nil:
		return fmt.Errorf("%w: %s/%s key %q -- pass -request <n>, the /flow-interactive request it runs for", ErrOperatorAskedNoRequest, projectKey, change, in.Key)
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
// UNIQUE (change_id, seq) constraint in 0010_run_records.sql.
// RecordDispatch checks for this exact constraint name rather than for any
// unique violation, so it never mistakes an unrelated conflict for the seq
// race it knows how to retry -- the same reasoning
// stageRunsAttemptConstraint carries.
const dispatchesSeqConstraint = "dispatches_seq_key"

// dispatchesKeyConstraint is the name given, explicitly, to the
// UNIQUE (change_id, session_token, dispatch_key) constraint in
// 0012_dispatch_key.sql. RecordDispatch names it in its ON CONFLICT clause
// so that recording a dispatch is idempotent under replay -- see that
// method's own doc comment. Naming the constraint rather than listing the
// columns is the same call findingsRefConstraint records.
const dispatchesKeyConstraint = "dispatches_key_key"

// findingsRefConstraint is the name given, explicitly, to the
// UNIQUE (change_id, ref) constraint in 0010_run_records.sql. UpsertFinding
// names it in its ON CONFLICT clause, so a fix round updates the existing
// row rather than being refused, and the record of a change's findings
// never accumulates a second row for one ref.
const findingsRefConstraint = "findings_ref_key"

// findingsSupersedesFK, findingsRegressionOfFK,
// findingsSupersedesNotSelfCheck and findingsRegressionOfNotSelfCheck are
// the names given, explicitly, to the two lineage foreign keys and the two
// self-link CHECKs in 0024_finding_lineage.sql. UpsertFinding checks for
// these exact constraint names when it translates a foreign-key or CHECK
// violation into ErrFindingLinkInvalid, so it knows WHICH link was refused
// and can name the ref that hop carried -- the same
// constraint-name-is-contract reasoning findingsRefConstraint records. All
// four are constants, not literals at the switch: a migration renaming a
// constraint then fails here as a wrong-name mismatch the tests catch,
// never as a silently unmatched case that surfaces as a 500.
const (
	findingsSupersedesFK             = "findings_supersedes_fk"
	findingsRegressionOfFK           = "findings_regression_of_fk"
	findingsSupersedesNotSelfCheck   = "findings_supersedes_not_self"
	findingsRegressionOfNotSelfCheck = "findings_regression_of_not_self"
)

// decisionsSessionConstraint is the name given, explicitly, to the
// UNIQUE (change_id, session_token) constraint in 0019_decisions.sql.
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
// losing a seq race before giving up with ErrTooManyDispatchSeqCollisions.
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
// THE WRITE IS IDEMPOTENT under in.Key. A record write that could not reach
// the store is journalled and replayed later, and a *lost response* is
// indistinguishable to the caller from a store that was never reached: the
// row may already exist. Without a key to collide on, the replay would
// allocate a fresh seq and insert a second row for one logical dispatch,
// and the harvester would then attribute that dispatch's tokens across two
// rows -- one logical dispatch counted twice in every cost figure derived
// from this table. UpsertFinding and SetFindingStatus are both idempotent
// already; this is the third write, and it is the one whose duplicate costs
// money rather than merely tidiness.
//
// The key is (change, session token, key), and the reason that is the right
// key is that a replay reproduces it EXACTLY. The journal stores the
// request as it was built, so the literal the caller wrote for -key and the
// literal it wrote for -session-token both come back byte for byte; nothing
// in the key is derived from the clock, from the store's own allocation, or
// from anything else the second attempt would compute afresh. A `begin`
// replayed twice therefore reaches ON CONFLICT and returns the row already
// there, with its original seq.
//
// A dispatch recorded with an empty Key is inserted and never deduplicated:
// the constraint spans nullable columns, and SQL treats two NULLs as
// distinct. `flow record dispatch begin` requires the flag, so that path
// is not reachable from this repository's own callers.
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
		if isUniqueViolation(err, dispatchesSeqConstraint) || isUniqueViolation(err, stageRunsAttemptConstraint) {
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
	          cause, session_token, started_at, ended_at, metrics, notes, agent_id, dispatch_key,
	          diff_base, effort, round_base, pair_pick, request, retimed, policy_role, cause_detail, time_split`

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

// dispatchRowScanner is the one method scanDispatchRow needs, satisfied by
// both pgx.Row (a QueryRow result) and pgx.Rows (one row of a Query
// result), so the insert path and the read path share one decode.
type dispatchRowScanner interface {
	Scan(dest ...any) error
}

// prefixScanner scans a row's leading column into first, then the rest
// through the wrapped scanner's caller -- a batch read's change_id ahead
// of a shared column list.
type prefixScanner struct {
	row   dispatchRowScanner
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
func scanDispatchRow(row dispatchRowScanner) (records.Dispatch, error) {
	var (
		d            records.Dispatch
		agentID      *string
		taskID       *string
		slot         *string
		commitSHA    *string
		outcome      *string
		cause        *string
		sessionToken *string
		notes        *string
		dispatchKey  *string
		diffBase     *string
		roundBase    *string
		pairPick     *string
		policyRole   *string
		causeDetail  *string
		bag          []byte
		retimed      []byte
		timeSplit    []byte
	)
	if err := row.Scan(
		&d.ID, &d.Seq, &d.StageRunID, &taskID, &d.Role, &slot, &d.Model, &commitSHA, &outcome,
		&cause, &sessionToken, &d.StartedAt, &d.EndedAt, &bag, &notes, &agentID, &dispatchKey,
		&diffBase, &d.Effort, &roundBase, &pairPick, &d.Request, &retimed, &policyRole, &causeDetail, &timeSplit,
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
	d.CommitSHA = derefOrEmpty(commitSHA)
	d.Outcome = derefOrEmpty(outcome)
	d.Cause = derefOrEmpty(cause)
	d.CauseDetail = derefOrEmpty(causeDetail)
	d.SessionToken = derefOrEmpty(sessionToken)
	d.Notes = derefOrEmpty(notes)
	d.Key = derefOrEmpty(dispatchKey)
	d.DiffBase = derefOrEmpty(diffBase)
	d.RoundBase = derefOrEmpty(roundBase)
	d.PairPick = derefOrEmpty(pairPick)
	d.PolicyRole = derefOrEmpty(policyRole)
	d.Metrics = bag
	d.TimeSplit = storedSplit(timeSplit)
	return d, nil
}

// insertDispatch is one attempt at RecordDispatch's insert, separated so
// the retry loop above reads as the policy it is. A lost race for a seq
// surfaces here as a unique violation on dispatches_seq_key, which the loop
// keys on.
//
// A collision on dispatches_key_key is a different thing entirely and is
// NOT a race: it means this exact dispatch has already been recorded, so
// the statement resolves it here rather than returning it to the loop. The
// DO UPDATE writes the conflict key back onto itself -- a genuine no-op --
// purely so that RETURNING yields the existing row; DO NOTHING would return
// no row at all and leave the caller unable to tell a replayed write from a
// change that does not exist.
// reBegin is a begin (no ended_at) onto a row that ended aborted, or that
// ended before this begin started: the re-dispatch of an aborted loop key, or
// of the same key after its row closed, reopens that row with the new
// begin's diff base, so the OPEN check and its attribution window see the
// re-run rather than the earlier attempt. A journal replay of the original
// begin started before the row ended and reopens nothing. An open
// row takes an earlier re-begin's instant, so `flow record dispatch backfill`
// repairs a row begun after its commit.
//
// A repeated begin takes the new begin's slot, model and effort, last begin
// wins -- a journal replay carries the same values, so it stays a no-op -- so
// a re-dispatch on a new pair never keeps the stale one (KAN-912).
// That holds only for in-order replay: the reconciler replays the journal
// asynchronously, so a begin journaled before a newer begin reached the store
// is replayed after it and sets the row back to the older pair.
const reBegin = `(EXCLUDED.ended_at IS NULL AND (dispatches.outcome = 'aborted' OR EXCLUDED.started_at > dispatches.ended_at))`

// autoStageLockNamespace serialises openAutoStageRun per change, so two
// dispatches begun together with no stage open share one auto run.
const autoStageLockNamespace = 185_005

// recordDispatchTx inserts the dispatch in one transaction, linked to the
// stage run holding its begin instant (dispatch_stage_run) or, when none
// resolves, to the auto stage run openAutoStageRun opens for it, if any.
func (s *Store) recordDispatchTx(ctx context.Context, projectKey, change string, in records.Dispatch) (records.Dispatch, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return records.Dispatch{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := checkPlannerKey(ctx, tx, projectKey, change, in); err != nil {
		return records.Dispatch{}, err
	}
	if err := checkOperatorAsked(ctx, tx, projectKey, change, in); err != nil {
		return records.Dispatch{}, err
	}
	if in.StageRunID == nil {
		// The stage run holding the begin instant, by the rule
		// 0069_dispatch_stage_run.sql states -- among the runs of the
		// dispatch's own request when it carries one, so executors in flight
		// together never link into each other's runs; NULL (or an unknown
		// change, which insertDispatch reports) falls through to the auto run.
		q := `SELECT dispatch_stage_run(c.id, $3, $4) FROM changes c WHERE c.project_key = $1 AND c.name = $2`
		args := []any{projectKey, change, nullIfEmpty(in.SessionToken), in.StartedAt}
		if in.Request != nil {
			q, args = requestStageRun, append(args, *in.Request)
		}
		err := tx.QueryRow(ctx, q, args...).Scan(&in.StageRunID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return records.Dispatch{}, err
		}
	}
	if in.StageRunID == nil {
		if in.StageRunID, err = openAutoStageRun(ctx, tx, projectKey, change, in); err != nil {
			return records.Dispatch{}, err
		}
	}
	out, err := insertDispatch(ctx, tx, projectKey, change, in)
	if err != nil {
		return records.Dispatch{}, err
	}
	return out, tx.Commit(ctx)
}

// requestStageRun is dispatch_stage_run's rule (0069_dispatch_stage_run.sql)
// over the change's runs of request $5, or over its request-less runs when
// none of request $5 holds the instant -- never another request's.
const requestStageRun = `
	WITH covering AS (
		SELECT sr.id, sr.session_token, sr.request_n FROM stage_runs sr JOIN changes c ON c.id = sr.change_id
		WHERE c.project_key = $1 AND c.name = $2 AND (sr.request_n = $5 OR sr.request_n IS NULL)
		  AND sr.started_at <= $4 AND (sr.ended_at IS NULL OR $4 < sr.ended_at)
	), candidates AS (
		SELECT id, session_token FROM covering
		WHERE request_n IS NOT DISTINCT FROM
			(CASE WHEN EXISTS (SELECT 1 FROM covering WHERE request_n = $5) THEN $5::int END)
	), same_token AS (
		SELECT id FROM candidates WHERE session_token = $3
	)
	SELECT CASE
		WHEN (SELECT COUNT(*) FROM same_token) = 1 THEN (SELECT id FROM same_token)
		WHEN (SELECT COUNT(*) FROM candidates) = 1 THEN (SELECT id FROM candidates)
	END`

// autoStageFor derives the stage an auto-opened run carries from the
// dispatch key's shape.
func autoStageFor(key string) string {
	switch {
	case strings.HasPrefix(key, "self-review-"):
		return "flow.self-review"
	case strings.HasPrefix(key, "pipeline-fix-"):
		return "flow.pipeline-fix"
	case strings.HasPrefix(key, "panel-"), strings.HasPrefix(key, "full-suite-fix-"),
		strings.HasPrefix(key, "fix-") && strings.HasSuffix(key, "-review"):
		return "flow.review"
	case strings.HasPrefix(key, "plan-"): // /flow's planner
		return "flow.plan"
	case strings.HasPrefix(key, "visual-verify"), strings.HasPrefix(key, "verify"):
		return "flow.verify"
	default: // task-* and anything unrecognised
		return "flow.implement"
	}
}

// openAutoStageRun opens a stage run marked auto_opened when the begin links
// to no recorded run (dispatch_stage_run) and the change has no open stage
// run -- of the dispatch's own request or none, when it carries one -- so every dispatch begin lands inside one: work a run
// marked no stage for is otherwise invisible to every stage-run view. It
// returns the new run's id, or nil when a run is open, the change is
// unknown (insertDispatch reports that), or the begin replays a row already
// recorded. The run takes the command, harness and repo root of the
// change's latest run (/flow when there is none), and the dispatch's own
// session token and id so harvesting attributes it as a marked stage. A
// /flow-interactive run carries the dispatch's own request, else the
// change's request when exactly one is open, and none otherwise (kan-1070
// self-review, F3): a run opened for one executor in flight is never
// request-less, so no other request's begin supersedes it.
// EndDispatch closes it once its last open dispatch ends; an explicit stage
// begin on the change supersedes it (insertStageRunAndSupersede). A
// dispatch begun at an instant some recorded stage run already covers to its
// end opens nothing: the watcher has committed past that time and would never
// fill the run (KAN-1071; the empty runs 18126, 18225, 18245).
func openAutoStageRun(ctx context.Context, tx pgx.Tx, projectKey, change string, in records.Dispatch) (*int64, error) {
	var changeID int64
	err := tx.QueryRow(ctx, `SELECT id FROM changes WHERE project_key = $1 AND name = $2`, projectKey, change).Scan(&changeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, int32(autoStageLockNamespace), int32(changeID)); err != nil {
		return nil, err
	}
	var skip bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM stage_runs WHERE change_id = $1 AND ended_at IS NULL
		               AND ($5::int IS NULL OR request_n IS NULL OR request_n = $5))
		    OR EXISTS (SELECT 1 FROM dispatches WHERE change_id = $1 AND session_token = $2 AND dispatch_key = $3)
		    OR EXISTS (SELECT 1 FROM stage_runs WHERE change_id = $1 AND ended_at > $4)`,
		changeID, nullIfEmpty(in.SessionToken), nullIfEmpty(in.Key), in.StartedAt, in.Request).Scan(&skip); err != nil {
		return nil, err
	}
	if skip {
		return nil, nil
	}
	var id int64
	err = tx.QueryRow(ctx, `
		WITH latest AS (
			SELECT command, harness, repo_root FROM stage_runs
			WHERE change_id = $1 ORDER BY started_at DESC, id DESC LIMIT 1
		), cmd AS (
			SELECT COALESCE((SELECT command FROM latest), '/flow') AS command
		)
		INSERT INTO stage_runs (
			change_id, repo_root, harness, session_id, session_token, command, stage, attempt, started_at, metrics, auto_opened, request_n
		)
		SELECT $1, (SELECT repo_root FROM latest),
			COALESCE(
				(SELECT harness FROM stage_runs WHERE session_token = $3 ORDER BY id DESC LIMIT 1),
				(SELECT harness FROM latest), 'claude-code'),
			COALESCE($2, (SELECT session_id FROM stage_runs WHERE session_token = $3 AND session_id IS NOT NULL LIMIT 1)),
			$3, cmd.command, $4::text,
			COALESCE((SELECT MAX(attempt) FROM stage_runs WHERE change_id = $1 AND command = cmd.command AND stage = $4::text), 0) + 1,
			$5, '{}'::jsonb, true,
			CASE WHEN cmd.command = '/flow-interactive' THEN COALESCE($6::int,
				(SELECT MIN(n) FROM requests WHERE change_id = $1 AND outcome IS NULL HAVING COUNT(*) = 1))
			END
		FROM cmd
		RETURNING id`,
		changeID, nullIfEmpty(in.SessionID), nullIfEmpty(in.SessionToken), autoStageFor(in.Key), in.StartedAt, in.Request).Scan(&id)
	if err != nil {
		return nil, err
	}
	return &id, nil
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
			session_token, started_at, ended_at, metrics, notes, agent_id, dispatch_key,
			diff_base, effort, session_id, round_base, pair_pick, request, policy_role
		)
		SELECT
			c.id, $3,
			COALESCE((SELECT MAX(d.seq) FROM dispatches d WHERE d.change_id = c.id), 0) + 1,
			$4, $5, canonical_slot($6), $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		ON CONFLICT ON CONSTRAINT `+dispatchesKeyConstraint+` DO UPDATE SET
			dispatch_key = EXCLUDED.dispatch_key,
			-- a moved begin re-links to the run holding the new instant (EXCLUDED's link is that derivation)
			stage_run_id = CASE WHEN `+reBegin+` OR (dispatches.ended_at IS NULL AND dispatches.outcome IS NULL AND EXCLUDED.started_at < dispatches.started_at) THEN EXCLUDED.stage_run_id ELSE dispatches.stage_run_id END,
			started_at = CASE WHEN `+reBegin+` THEN EXCLUDED.started_at WHEN dispatches.ended_at IS NULL AND dispatches.outcome IS NULL AND EXCLUDED.started_at < dispatches.started_at THEN EXCLUDED.started_at ELSE dispatches.started_at END,
			ended_at = CASE WHEN `+reBegin+` THEN NULL ELSE dispatches.ended_at END,
			cause = CASE WHEN `+reBegin+` THEN NULL ELSE dispatches.cause END,
			cause_detail = CASE WHEN `+reBegin+` THEN NULL ELSE dispatches.cause_detail END,
			outcome = CASE WHEN `+reBegin+` THEN NULL ELSE dispatches.outcome END,
			agent_id = CASE WHEN `+reBegin+` THEN EXCLUDED.agent_id ELSE dispatches.agent_id END,
			diff_base = CASE WHEN `+reBegin+` THEN COALESCE(EXCLUDED.diff_base, dispatches.diff_base) ELSE dispatches.diff_base END,
			slot = EXCLUDED.slot,
			model = EXCLUDED.model,
			effort = EXCLUDED.effort,
			pair_pick = EXCLUDED.pair_pick,
			policy_role = COALESCE(EXCLUDED.policy_role, dispatches.policy_role),
			request = COALESCE(EXCLUDED.request, dispatches.request)
		RETURNING `+dispatchColumns+`
	`,
		projectKey, change, in.StageRunID, nullIfEmpty(in.TaskID), in.Role, nullIfEmpty(in.Slot),
		in.Model, nullIfEmpty(in.CommitSHA), nullIfEmpty(in.Outcome), nullIfEmpty(in.SessionToken),
		in.StartedAt, in.EndedAt, metrics, nullIfEmpty(in.Notes), nullIfEmpty(in.AgentID),
		nullIfEmpty(in.Key), nullIfEmpty(in.DiffBase), effort, nullIfEmpty(in.SessionID),
		nullIfEmpty(in.RoundBase), nullIfEmpty(in.PairPick), in.Request, nullIfEmpty(in.PolicyRole),
	))
}

// EndDispatch closes the dispatch named by in.SessionToken and in.Key,
// writing the three facts that are knowable only at its close: the commit
// it produced, how it ended, and when.
//
// IT IS THE HALF THAT CLOSES THE ATTRIBUTION WINDOW, and that is why it
// exists as a call of its own rather than as columns on the insert. A
// dispatch row whose ended_at is NULL is an OPEN window
// (harvest.DispatchWindow.contains), and an open window goes on containing
// every later timestamp forever: a dispatch that is never closed keeps
// claiming usage that belongs to the dispatches that followed it. Before
// this call existed no production path set ended_at at all, so every window
// this table produced was open.
//
// It is idempotent by construction: replaying it writes the same three
// values onto the same row. A key naming no row is ErrDispatchNotFound
// rather than a silent no-op -- see the CLI's own classification for why
// that is a *retryable* answer for this one write and not a definitive one,
// the begin it closes possibly still sitting in the journal ahead of it.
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
// row never goes on claiming a block its outcome no longer reports
// (KAN-510).
//
// A caller-reported token report (KAN-525) is written into the bag in the
// same statement, when in.Tokens is non-nil: "tokens.main" is set to the
// marshalled report and the top-level "reported" stamp to true, and where
// there is no report the parameter is a real NULL so the whole expression
// resolves to d.metrics unchanged. REPLACE, never jsonb_deep_add: a
// journalled end whose response was lost is replayed carrying the
// identical report, and an add would sum it onto itself -- doubling the
// one figure this write exists to record -- where a replace is idempotent
// under the replay the key system already promises. The report lands
// through a top-level || merge rather than a jsonb_set('{tokens,main}')
// path deliberately: jsonb_set creates only a path's last element, so on
// the empty bag an inline dispatch starts from it would silently write
// nothing -- while || over COALESCE(metrics->'tokens', '{}') both creates
// the tokens object and preserves a sidechain bucket the harvester may
// already have written, which the caller's report must never be a
// casualty of.
//
// An inline row with no token report closing under minInlineWindow after
// its begin with outcome completed is refused with ErrInlineWindowTooShort
// (a blocked or aborted row legitimately ends early): begin and end recorded
// together after the work leave the harvester a zero-width window to credit.
//
// A closed row keeps its end: a second end -- the run's re-point after an
// autosquash -- updates its commit and outcome only, and a closed row's end
// moves only through flow record dispatch retime (kan-1046 self-review, 1a).
func (s *Store) EndDispatch(ctx context.Context, projectKey, change string, in records.DispatchEnd) (records.Dispatch, error) {
	// Held as a string, never a []byte: pgx binds a []byte as bytea, and a
	// bytea reaching the statement's tokens cast reads as NULL -- the
	// report would silently vanish and only the "reported" stamp would
	// land. A string binds as text, which the cast reads. Where there is
	// no report the parameter is a real NULL, never an empty string, since
	// ''::jsonb is invalid input rather than absence.
	var reportParam any
	if in.Tokens != nil {
		b, err := json.Marshal(in.Tokens)
		if err != nil {
			return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: marshal token report: %w", in.Key, projectKey, change, err)
		}
		reportParam = string(b)
	}
	// Judged before the statement, not beside ErrDispatchNotFound below:
	// a placeholder id is the caller's mistake however the lookup lands,
	// and refusing here leaves the row begin wrote untouched -- the
	// window stays open and the daemon's stamp can still fill the
	// identifier (KAN-560).
	if err := validateAgentID(in.AgentID); err != nil {
		return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: %w", in.Key, projectKey, change, err)
	}
	if in.Tokens != nil {
		var harvested bool
		if err := s.pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM stage_runs WHERE session_token = $1 AND harness = ANY($2))`,
			in.SessionToken, harvestedHarnesses).Scan(&harvested); err != nil {
			return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: read session harness: %w", in.Key, projectKey, change, err)
		}
		if harvested {
			return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q -- session token %q runs on a harness whose transcript the harvester reads; drop -tokens, and record a begin and commit made in one call with flow record dispatch backfill -agent-id inline -commit <sha>", ErrTokensOnHarvestedSession, projectKey, change, in.Key, in.SessionToken)
		}
	}
	var agentID *string
	var startedAt time.Time
	var endWrittenAt *time.Time
	readErr := s.pool.QueryRow(ctx, `
		SELECT d.agent_id, d.started_at, d.end_written_at
		FROM dispatches d JOIN changes c ON c.id = d.change_id
		WHERE c.project_key = $1 AND c.name = $2
		  AND d.session_token = $3 AND d.dispatch_key = $4`,
		projectKey, change, in.SessionToken, in.Key).Scan(&agentID, &startedAt, &endWrittenAt)
	// end_written_at, not ended_at: a re-point leaves a closed row's ended_at
	// where it was, so only the write stamp orders a replayed re-point
	// against a later live one. A ReEnd is ApplyDispatchEndAt's restamp
	// following the end it just wrote, never judged against that write.
	if readErr == nil && !in.JournalledAt.IsZero() && !in.ReEnd && endWrittenAt != nil && endWrittenAt.After(in.JournalledAt) {
		return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q end written %s, replayed end journalled %s", ErrDispatchEndSuperseded, projectKey, change, in.Key, endWrittenAt.UTC().Format(time.RFC3339Nano), in.JournalledAt.UTC().Format(time.RFC3339Nano))
	}
	// An inline end carrying a derived start moves an inline row begun
	// late back to it, before any window check reads the start (kan-1044
	// self-review, F1-b).
	inline := in.AgentID == "inline" || (in.AgentID == "" && agentID != nil && *agentID == "inline")
	var movedStart *time.Time
	if readErr == nil && inline && in.StartedAt != nil && in.StartedAt.Before(startedAt) {
		startedAt = *in.StartedAt
		movedStart = &startedAt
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
	// A commit older than the begin, on any row, inline or not: the begin was
	// recorded after the work it opens (kan-1083 self-review, F13: row 9825
	// was not inline at its end, and nothing refused it).
	if readErr == nil && in.CommitAt != nil && in.CommitAt.Before(startedAt.Truncate(time.Second)) {
		return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q begun %s, its commit made %s -- record begin when the work starts, or correct it with flow record dispatch retime and the real instants", ErrInlineBegunAfterCommit, projectKey, change, in.Key, startedAt.UTC().Format(time.RFC3339), in.CommitAt.UTC().Format(time.RFC3339))
	}
	if in.Outcome == "completed" {
		err := readErr
		if err == nil && !inline && in.Tokens == nil && in.EndedAt.Sub(startedAt) < minInlineWindow {
			var harvested bool
			if err := s.pool.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM stage_runs WHERE session_token = $1 AND harness = ANY($2))`,
				in.SessionToken, harvestedHarnesses).Scan(&harvested); err != nil {
				return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: read session harness: %w", in.Key, projectKey, change, err)
			}
			if harvested {
				return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q closed %s after its begin -- begin the row before the Agent call and end it once it returns, or record the real instants with flow record dispatch backfill", ErrDispatchWindowTooShort, projectKey, change, in.Key, in.EndedAt.Sub(startedAt))
			}
		}
		if err == nil && inline {
			if in.Tokens == nil && in.EndedAt.Sub(startedAt) < minInlineWindow {
				return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q closed %s after its begin -- record begin when the work starts and end once its commit lands, or pass -tokens where no transcript is harvested", ErrInlineWindowTooShort, projectKey, change, in.Key, in.EndedAt.Sub(startedAt))
			}
			if strings.HasPrefix(in.Key, "task-") && strings.Contains(in.Key, "-implementer") && in.CommitSHA == "" {
				return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q -- pass -commit <the task's commit>, or record it with flow record dispatch backfill and the real instants", ErrInlineCommitMissing, projectKey, change, in.Key)
			}
		}
	}
	// An end naming the row's own agent extends it too: a resumed agent stops
	// again after its first end, which would otherwise keep that stop's instant.
	// An inline verifier row's later end extends it: flow-guard run-verify-list
	// ends one row per group under one key, and the test group's end is the
	// stage's finish (kan-1075 self-review, F4). GREATEST skips a NULL.
	out, err := scanDispatchRow(s.pool.QueryRow(ctx, `
		UPDATE dispatches d
		SET commit_sha = $5, outcome = $6, ended_at = CASE WHEN $12 THEN $7 WHEN d.agent_id = $8 AND d.agent_id <> 'inline' OR d.agent_id = 'inline' AND dispatch_class(d.role) = 'verifier' THEN GREATEST(d.ended_at, $7) ELSE COALESCE(d.ended_at, $7) END, end_written_at = now(), started_at = COALESCE($13, d.started_at), agent_id = COALESCE($8, d.agent_id),
		    cause = $9, cause_detail = $14, diff_base = COALESCE($11, d.diff_base),
		    metrics = CASE WHEN $10::text IS NULL THEN d.metrics
		               ELSE jsonb_set(
		                     d.metrics || jsonb_build_object(
		                       'tokens',
		                       COALESCE(d.metrics->'tokens', '{}'::jsonb)
		                         || jsonb_build_object('main', $10::text::jsonb)
		                     ),
		                     '{reported}', 'true'::jsonb)
		       END
		FROM changes c
		WHERE c.id = d.change_id AND c.project_key = $1 AND c.name = $2
		  AND d.session_token = $3 AND d.dispatch_key = $4
		RETURNING `+qualifiedDispatchColumns("d"),
		projectKey, change, in.SessionToken, in.Key,
		nullIfEmpty(in.CommitSHA), nullIfEmpty(in.Outcome), in.EndedAt, nullIfEmpty(in.AgentID),
		nullIfEmpty(in.Cause),
		reportParam, nullIfEmpty(in.DiffBase), in.ReEnd, movedStart, nullIfEmpty(in.CauseDetail),
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Dispatch{}, fmt.Errorf("%w: %s/%s key %q", ErrDispatchNotFound, projectKey, change, in.Key)
		}
		return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: %w", in.Key, projectKey, change, err)
	}
	// An auto-opened run (openAutoStageRun) ends with its last open dispatch.
	if out.StageRunID != nil && out.EndedAt != nil {
		if _, err := s.pool.Exec(ctx, `
			UPDATE stage_runs sr SET ended_at = GREATEST($2, sr.started_at), outcome = 'completed'
			WHERE sr.id = $1 AND sr.auto_opened AND sr.ended_at IS NULL
			  AND NOT EXISTS (SELECT 1 FROM dispatches d WHERE d.stage_run_id = sr.id AND d.ended_at IS NULL)`,
			*out.StageRunID, *out.EndedAt); err != nil {
			return records.Dispatch{}, fmt.Errorf("store: end dispatch %q for %s/%s: close auto stage run: %w", in.Key, projectKey, change, err)
		}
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
// A finding recorded with a deferral category whose status is not
// `deferred` is refused with ErrCategoryNotDeferred before the statement
// runs: the category names the mechanism a finding was deferred for, so on
// any other status it is a caller contradiction, the same shape of mistake
// the store's Minor-only rule refuses one layer out. The conflict update
// rewrites the column from EXCLUDED like every other restated field, so a
// fix round restating F1 as fixed clears a category an earlier deferral
// had set.
//
// dispatch_id is resolved from in.DispatchSeq in the same statement, by a
// scalar subquery over the same change's dispatches. Seq is the only
// identifier a caller has -- the row id is this package's own bookkeeping,
// and internal/api never sees one -- so the translation belongs here
// rather than in a caller that would have to query for it first. A nil
// DispatchSeq, and a seq the change holds no dispatch under, both leave
// the column NULL: a finding no single dispatch raised is a legitimate
// case, and this column records the raising slot where it is known rather
// than refusing the finding where it is not.
//
// A status that is the bare word `withdrawn` is refused with
// ErrWithdrawnReasonMissing before the statement runs (KAN-791), the same
// before-the-statement posture the category rule above takes: a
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
		regression  *string
		category    *string
		taskID      *string
		created     bool
	)

	if in.Category != "" && !strings.HasPrefix(in.Status, "deferred") {
		return records.Finding{}, false, fmt.Errorf("%w: %s in %s/%s", ErrCategoryNotDeferred, in.Ref, projectKey, change)
	}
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
			change_id, dispatch_id, ref, round, slot, severity, location, note, status, deferral_category, reproducer,
			supersedes, regression_of, task_id
		)
		SELECT
			c.id,
			(SELECT d.id FROM dispatches d WHERE d.change_id = c.id AND d.seq = $4::int),
			$3, $5, canonical_slot($6), $7, $8, $9, $10, $12, $11, $13, $14, $15
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		ON CONFLICT ON CONSTRAINT `+findingsRefConstraint+` DO UPDATE SET
			dispatch_id   = EXCLUDED.dispatch_id,
			round         = EXCLUDED.round,
			slot          = EXCLUDED.slot,
			severity      = EXCLUDED.severity,
			location      = EXCLUDED.location,
			note          = EXCLUDED.note,
			status        = EXCLUDED.status,
			deferral_category = EXCLUDED.deferral_category,
			reproducer    = EXCLUDED.reproducer,
			supersedes    = EXCLUDED.supersedes,
			regression_of = EXCLUDED.regression_of,
			task_id       = EXCLUDED.task_id
		RETURNING
			ref,
			(SELECT d.seq FROM dispatches d WHERE d.id = findings.dispatch_id),
			round, slot, severity, location, note, status, deferral_category, reproducer, supersedes, regression_of,
			task_id, xmax = 0
	`,
		projectKey, change, in.Ref, in.DispatchSeq, in.Round, in.Slot, in.Severity,
		nullIfEmpty(in.Location), in.Note, in.Status, nullIfEmpty(in.Reproducer),
		nullIfEmpty(in.Category), nullIfEmpty(in.Supersedes), nullIfEmpty(in.RegressionOf),
		nullIfEmpty(in.TaskID),
	).Scan(&out.Ref, &dispatchSeq, &out.Round, &out.Slot, &out.Severity, &location,
		&out.Note, &out.Status, &category, &reproducer, &supersedes, &regression, &taskID, &created)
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
			case pgErr.Code == "23503" && pgErr.ConstraintName == findingsRegressionOfFK:
				return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s is a regression of %s, which this change does not hold", ErrFindingLinkInvalid, in.Ref, projectKey, change, in.RegressionOf)
			case pgErr.Code == "23514" && pgErr.ConstraintName == findingsSupersedesNotSelfCheck:
				return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s cannot supersede itself", ErrFindingLinkInvalid, in.Ref, projectKey, change)
			case pgErr.Code == "23514" && pgErr.ConstraintName == findingsRegressionOfNotSelfCheck:
				return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s cannot be a regression of itself", ErrFindingLinkInvalid, in.Ref, projectKey, change)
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
	out.Category = derefOrEmpty(category)
	out.Supersedes = derefOrEmpty(supersedes)
	out.RegressionOf = derefOrEmpty(regression)
	out.TaskID = derefOrEmpty(taskID)

	// The pattern occurrence is its own statement, not a CTE folded into
	// the finding upsert: each half converges on its own named constraint
	// -- (change_id, ref) and (change_id, finding_ref) -- so a replayed
	// write lands the same two rows the first attempt did, and a finding
	// whose occurrence write failed has the finding row a retry can
	// relabel. A re-sent pattern relabels the occurrence, last-write-wins
	// -- the same semantics every other finding column's update path has.
	if in.Pattern != "" {
		pattern := normalizePattern(in.Pattern)
		if pattern == "" {
			return records.Finding{}, false, fmt.Errorf("%w: finding %s in %s/%s carries pattern %q",
				ErrFindingPatternInvalid, in.Ref, projectKey, change, in.Pattern)
		}
		tag, err := s.pool.Exec(ctx, `
			INSERT INTO finding_patterns (pattern, change_id, finding_ref)
			SELECT $3, c.id, $4
			FROM changes c
			WHERE c.project_key = $1 AND c.name = $2
			ON CONFLICT ON CONSTRAINT finding_patterns_occurrence_key DO UPDATE SET
				pattern = EXCLUDED.pattern
		`, projectKey, change, pattern, in.Ref)
		if err != nil {
			return records.Finding{}, false, fmt.Errorf("store: link finding %s to pattern %s for %s/%s: %w", in.Ref, pattern, projectKey, change, err)
		}
		if tag.RowsAffected() == 0 {
			return records.Finding{}, false, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		out.Pattern = pattern
	}
	return out, created, nil
}

// normalizePattern folds a pattern name to the registry's canonical form:
// lowercase, every run of non-alphanumeric characters folded to a single
// `-`, no leading or trailing `-` -- so "Restyled Row Loses its Handler!"
// and "restyled row loses its handler" label one pattern rather than two.
// A caller typing a pattern twice under two spellings is exactly the
// recurrence miscount this registry exists to prevent.
func normalizePattern(s string) string {
	var b strings.Builder
	dashed := true
	for _, r := range strings.ToLower(s) {
		alnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		switch {
		case alnum:
			b.WriteRune(r)
			dashed = false
		case !dashed:
			b.WriteByte('-')
			dashed = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// SetFindingStatus updates one finding's status and its deferral category,
// and nothing else -- the whole of what a fix round changes about a finding
// it has resolved. A ref the change holds no finding under is
// ErrFindingNotFound, not a silent no-op, so a caller's typo is reported
// rather than looking like a successful update.
//
// The category rides beside a `deferred <reason>` status and nowhere else:
// a non-empty category on any other status is refused with
// ErrCategoryNotDeferred before the statement runs, and a category-less
// call clears whatever an earlier deferral wrote, since the column's only
// meaning is the one its status gives it.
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
// ErrWithdrawnReasonMissing before the statement runs (KAN-791): a
// reasonless withdrawal is the silent drop the finding-status contract
// forbids, and this function -- not the CLI's validator -- is the last
// gate an HTTP write or a replayed journal entry crosses, so the store
// refuses the shape too rather than storing a status the next pass cannot
// audit.
func (s *Store) SetFindingStatus(ctx context.Context, projectKey, change, ref, status, category string) error {
	deferred := strings.HasPrefix(status, "deferred")

	if category != "" && !deferred {
		return fmt.Errorf("%w: %s in %s/%s", ErrCategoryNotDeferred, ref, projectKey, change)
	}

	if withdrawnWithoutReason(status) {
		return fmt.Errorf("%w: %s in %s/%s", ErrWithdrawnReasonMissing, ref, projectKey, change)
	}

	query := `
		UPDATE findings f
		SET status = $4, deferral_category = $5
		FROM changes c
		WHERE c.id = f.change_id AND c.project_key = $1 AND c.name = $2 AND f.ref = $3`
	if deferred {
		query += ` AND f.severity ILIKE 'Minor'`
	}

	tag, err := s.pool.Exec(ctx, query, projectKey, change, ref, status, nullIfEmpty(category))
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

// ListFindingPatterns answers the registry question a panel asks before it
// trusts its own recall: for each pattern labeled anywhere in the project,
// how many findings carry it, across how many changes, and when the first
// and last occurrences were labeled. The pattern name is the normalized
// form the write path stored, so all of a pattern's spellings count as the
// one row that answers the recurrence question. Rows order most-recurring
// first, name breaking ties, so the summary reads as a ranking without a
// second query.
func (s *Store) ListFindingPatterns(ctx context.Context, projectKey string) ([]records.FindingPatternSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT fp.pattern, count(*), count(DISTINCT c.name), min(fp.created_at), max(fp.created_at)
		FROM finding_patterns fp
		JOIN changes c ON c.id = fp.change_id
		WHERE c.project_key = $1
		GROUP BY fp.pattern
		ORDER BY count(*) DESC, fp.pattern
	`, projectKey)
	if err != nil {
		return nil, fmt.Errorf("store: list finding patterns for %s: %w", projectKey, err)
	}
	defer rows.Close()

	var out []records.FindingPatternSummary
	for rows.Next() {
		var r records.FindingPatternSummary
		if err := rows.Scan(&r.Pattern, &r.Occurrences, &r.Changes, &r.FirstSeen, &r.LastSeen); err != nil {
			return nil, fmt.Errorf("store: scan finding pattern summary: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list finding patterns for %s: %w", projectKey, err)
	}
	return out, nil
}

// ListFindingPatternOccurrences is the detail read behind one summary row:
// every finding the project has labeled with the pattern, joined with its
// change and finding identity and ordered oldest labeling first, so a
// panel reads the recurrence as history rather than as a count. The name
// is normalized here exactly as the write path normalizes it, so a caller
// need not guess the canonical spelling; a name no finding carries is an
// empty list, the same contract the findings reads keep.
func (s *Store) ListFindingPatternOccurrences(ctx context.Context, projectKey, pattern string) ([]records.FindingPatternOccurrence, error) {
	normalized := normalizePattern(pattern)
	if normalized == "" {
		return nil, fmt.Errorf("%w: %q", ErrFindingPatternInvalid, pattern)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.name, f.ref, f.severity, f.status, f.note, fp.created_at
		FROM finding_patterns fp
		JOIN changes c ON c.id = fp.change_id
		JOIN findings f ON f.change_id = fp.change_id AND f.ref = fp.finding_ref
		WHERE c.project_key = $1 AND fp.pattern = $2
		ORDER BY fp.created_at, c.name, f.ref
	`, projectKey, normalized)
	if err != nil {
		return nil, fmt.Errorf("store: list occurrences of finding pattern %s for %s: %w", pattern, projectKey, err)
	}
	defer rows.Close()

	var out []records.FindingPatternOccurrence
	for rows.Next() {
		var r records.FindingPatternOccurrence
		if err := rows.Scan(&r.Change, &r.Ref, &r.Severity, &r.Status, &r.Note, &r.RecordedAt); err != nil {
			return nil, fmt.Errorf("store: scan finding pattern occurrence: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list occurrences of finding pattern %s for %s: %w", pattern, projectKey, err)
	}
	return out, nil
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

// changeSummariesChangeConstraint is the name given, explicitly, to the
// UNIQUE (change_id) constraint in 0030_change_summaries.sql.
// RecordChangeSummary names it in its ON CONFLICT clause for the same
// reason decisionsSessionConstraint is named rather than left as a column
// list: a replayed write reaches the row the run already recorded instead
// of being refused, and the per-change uniqueness alone is what makes the
// write idempotent -- no session token is part of this record's identity,
// because a change's summary is the change's current verdict, not a
// per-run row.
const changeSummariesChangeConstraint = "change_summaries_change_key"

// ErrInvalidChangeSummary is returned by RecordChangeSummary when the
// summary body is empty or whitespace-only -- the store-level counterpart
// to api.ErrInvalidRecord, declared here rather than reused from
// internal/api because internal/store imports nothing above it in the
// dependency graph. A row that says nothing is not a summary: a recorded
// blank would read in the bundle as the change having said so.
var ErrInvalidChangeSummary = errors.New("store: invalid change summary")

// RecordChangeSummary records a change's summary -- the run's handoff
// report, stored verbatim as the Markdown the run wrote -- as one row per
// change, last write wins. A fix run's summary replaces the earlier one:
// the change's current verdict is the one the self-review bundle serves.
//
// The write is idempotent under the per-change unique constraint, which is
// the whole of the replay story: a journalled write replayed after a lost
// response reaches ON CONFLICT and updates the row the first attempt
// inserted, and no session token is needed to provide that property
// because nothing here is per-run. The boolean reports whether the call
// created the row (the same `xmax = 0` shape RecordDecision returns), and
// ErrInvalidChangeSummary refuses an empty or whitespace-only body --
// validation the store does itself, never trusting the route above it.
func (s *Store) RecordChangeSummary(ctx context.Context, projectKey, change, summary string) (records.ChangeSummary, bool, error) {
	if strings.TrimSpace(summary) == "" {
		return records.ChangeSummary{}, false, fmt.Errorf("%w: summary is required", ErrInvalidChangeSummary)
	}

	var (
		out     records.ChangeSummary
		created bool
	)
	err := s.pool.QueryRow(ctx, `
		INSERT INTO change_summaries (change_id, summary)
		SELECT c.id, $3
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		ON CONFLICT ON CONSTRAINT `+changeSummariesChangeConstraint+` DO UPDATE SET
			summary     = EXCLUDED.summary,
			recorded_at = now()
		RETURNING id, summary, recorded_at, xmax = 0
	`, projectKey, change, summary).
		Scan(&out.ID, &out.Summary, &out.RecordedAt, &created)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.ChangeSummary{}, false, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.ChangeSummary{}, false, fmt.Errorf("store: record change summary for %s/%s: %w", projectKey, change, err)
	}
	return out, created, nil
}

// ChangeSummary reads a change's recorded summary -- the row the
// self-review bundle serves as its first source. A change with no recorded
// summary, like an unknown change, is ErrChangeNotFound rather than an
// empty row: the bundle's "a missing source is never fatal" rule reads the
// sentinel and reports the source skipped, never a blank that reads as the
// change having said nothing on purpose.
func (s *Store) ChangeSummary(ctx context.Context, projectKey, change string) (records.ChangeSummary, error) {
	var out records.ChangeSummary
	err := s.pool.QueryRow(ctx, `
		SELECT cs.id, cs.summary, cs.recorded_at
		FROM change_summaries cs
		JOIN changes c ON c.id = cs.change_id
		WHERE c.project_key = $1 AND c.name = $2
	`, projectKey, change).
		Scan(&out.ID, &out.Summary, &out.RecordedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.ChangeSummary{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.ChangeSummary{}, fmt.Errorf("store: change summary for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// MergeDispatchMetrics merges patch into a dispatch's metrics bag and never
// replaces it, recursively and as one atomic UPDATE rather than a
// caller-side read-modify-write -- see MergeMetrics' doc comment for why a
// stage run's bag needs both, which this column needs for the same reasons.
//
// The merge is jsonb_deep_add (0005_jsonb_deep_add.sql), not
// jsonb_deep_merge: structurally the same recursive merge, with the one
// added case that two numbers at the same key sum instead of the second
// replacing the first. That case is the whole difference between a
// dispatch's figures being right and being the last batch's only. This
// column has exactly one writer -- the harvester's second attribution pass
// (internal/harvest, DispatchAttributor) -- and it sends a *batch delta*,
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

// RestampDispatch names dispatch id's agent outright and replaces the
// row's harvested "tokens" and "signals" with patch -- the repair for a row
// the harvester stamped with another agent's id, whose figures therefore
// came from that other agent's transcript. Unlike StampDispatchAgent it
// overwrites an existing agent_id, and unlike MergeDispatchMetrics it
// replaces rather than adds: patch is the true agent's whole usage, not a
// batch delta. Every other key of the bag is kept.
func (s *Store) RestampDispatch(ctx context.Context, dispatchID int64, agentID string, patch json.RawMessage) error {
	if patch == nil {
		return ErrNilMetricsPatch
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches
		SET agent_id = $2, metrics = (metrics - 'tokens' - 'signals') || $3::jsonb
		WHERE id = $1
	`, dispatchID, agentID, string(patch))
	if err != nil {
		return fmt.Errorf("store: restamp dispatch %d: %w", dispatchID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, dispatchID)
	}
	if err := s.PriceDispatch(ctx, dispatchID); err != nil {
		return fmt.Errorf("store: restamp dispatch %d: price: %w", dispatchID, err)
	}
	return nil
}

// ErrInvalidRetime is returned by RetimeDispatch for a retime with no
// reason, or one whose start falls after its end: an unaudited or inverted
// retime changes nothing.
var ErrInvalidRetime = errors.New("store: invalid retime")

// RetimeDispatch sets row in.ID's started_at and ended_at outright, and its
// commit_sha when in.CommitSHA is set -- the repair for a row whose begin or
// end was recorded after the work (kan-1003) -- and records the retime in
// the row's retimed audit: the reason and instant of this retime, and the
// instants the first retime replaced, kept across later ones (decision
// retime-jsonb-drop-old). The row must belong to projectKey/change; any
// other id is ErrDispatchNotFound.
func (s *Store) RetimeDispatch(ctx context.Context, projectKey, change string, in records.DispatchRetime) (records.Dispatch, error) {
	if strings.TrimSpace(in.Reason) == "" {
		return records.Dispatch{}, fmt.Errorf("%w: dispatch %d: a reason is required", ErrInvalidRetime, in.ID)
	}
	if in.StartedAt.After(in.EndedAt) {
		return records.Dispatch{}, fmt.Errorf("%w: dispatch %d: started %s after ended %s", ErrInvalidRetime, in.ID, in.StartedAt.Format(time.RFC3339), in.EndedAt.Format(time.RFC3339))
	}
	out, err := scanDispatchRow(s.pool.QueryRow(ctx, `
		UPDATE dispatches d SET
			started_at = $4,
			ended_at = $5,
			stage_run_id = dispatch_stage_run(d.change_id, d.session_token, $4),
			commit_sha = COALESCE(NULLIF($6, ''), d.commit_sha),
			retimed = jsonb_build_object(
				'reason', $7::text,
				'at', now(),
				'startedAt', COALESCE(d.retimed -> 'startedAt', to_jsonb(d.started_at)),
				'endedAt', COALESCE(d.retimed -> 'endedAt', to_jsonb(d.ended_at)))
		FROM changes c
		WHERE d.id = $1 AND d.change_id = c.id AND c.project_key = $2 AND c.name = $3
		RETURNING `+qualifiedDispatchColumns("d"), in.ID, projectKey, change, in.StartedAt, in.EndedAt, in.CommitSHA, in.Reason))
	if errors.Is(err, pgx.ErrNoRows) {
		return records.Dispatch{}, fmt.Errorf("%w: %d in %s/%s", ErrDispatchNotFound, in.ID, projectKey, change)
	}
	if err != nil {
		return records.Dispatch{}, fmt.Errorf("store: retime dispatch %d: %w", in.ID, err)
	}
	return out, nil
}

// RestampStampedEnds moves every non-inline agent row ended at or after since
// whose end carries sub-millisecond digits -- the daemon's own stamp;
// transcript ends are millisecond and CLI ends whole-second -- to its agent's
// last transcript write, when that write is before the end and not before
// the start, as api's agentEndOf judges a live end (kan-1044 self-review,
// F1-a). It returns the number of rows moved.
func (s *Store) RestampStampedEnds(ctx context.Context, since time.Time, agentEnd func(agentID string) (time.Time, bool)) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, agent_id, started_at, ended_at FROM dispatches
		WHERE ended_at >= $1 AND agent_id IS NOT NULL AND agent_id <> 'inline'
		  AND ended_at <> date_trunc('milliseconds', ended_at)`, since)
	if err != nil {
		return 0, fmt.Errorf("store: restamp stamped ends: %w", err)
	}
	type cand struct {
		id           int64
		agent        string
		started, end time.Time
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.agent, &c.started, &c.end); err != nil {
			rows.Close()
			return 0, fmt.Errorf("store: restamp stamped ends: %w", err)
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: restamp stamped ends: %w", err)
	}
	n := 0
	for _, c := range cands {
		at, ok := agentEnd(c.agent)
		if !ok || !at.Before(c.end) || at.Before(c.started) {
			continue
		}
		if _, err := s.pool.Exec(ctx, `UPDATE dispatches SET ended_at = $2 WHERE id = $1`, c.id, at); err != nil {
			return n, fmt.Errorf("store: restamp dispatch %d: %w", c.id, err)
		}
		n++
	}
	return n, nil
}

// DropDispatch deletes dispatch dropID, first moving its metrics.tokens onto
// keepID when keepID carries none and re-pointing any finding at keepID --
// the repair for a task's work recorded on two rows (kan-1044 self-review,
// F1-b). Two rows of different changes are refused and change nothing.
func (s *Store) DropDispatch(ctx context.Context, dropID, keepID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: drop dispatch %d: %w", dropID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var same bool
	if err := tx.QueryRow(ctx, `
		SELECT d.change_id = k.change_id FROM dispatches d, dispatches k
		WHERE d.id = $1 AND k.id = $2`, dropID, keepID).Scan(&same); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %d or %d", ErrDispatchNotFound, dropID, keepID)
		}
		return fmt.Errorf("store: drop dispatch %d: %w", dropID, err)
	}
	if !same || dropID == keepID {
		return fmt.Errorf("store: drop dispatch %d: keep row %d is the same row or another change's", dropID, keepID)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE dispatches k SET metrics = k.metrics || jsonb_build_object('tokens', d.metrics->'tokens')
		FROM dispatches d
		WHERE k.id = $2 AND d.id = $1 AND k.metrics->'tokens' IS NULL AND d.metrics->'tokens' IS NOT NULL`, dropID, keepID); err != nil {
		return fmt.Errorf("store: drop dispatch %d: move tokens: %w", dropID, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE findings SET dispatch_id = $2 WHERE dispatch_id = $1`, dropID, keepID); err != nil {
		return fmt.Errorf("store: drop dispatch %d: re-point findings: %w", dropID, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM dispatches WHERE id = $1`, dropID); err != nil {
		return fmt.Errorf("store: drop dispatch %d: %w", dropID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: drop dispatch %d: %w", dropID, err)
	}
	if err := s.PriceDispatch(ctx, keepID); err != nil {
		return fmt.Errorf("store: drop dispatch %d: price kept row %d: %w", dropID, keepID, err)
	}
	return nil
}

// SetDispatchOutcome sets dispatch id's outcome and cause outright -- the
// repair for a row a hand-run end closed with the wrong outcome (kan-1017's
// self-review). An empty cause is stored as NULL.
func (s *Store) SetDispatchOutcome(ctx context.Context, id int64, outcome, cause string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE dispatches SET outcome = $2, cause = $3 WHERE id = $1`, id, outcome, nullIfEmpty(cause))
	if err != nil {
		return fmt.Errorf("store: reoutcome dispatch %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, id)
	}
	return nil
}

// SetDispatchSlot sets reviewer dispatch id's slot -- the repair for a panel
// row recorded under one role of its joined key (kan-1061's self-review). A
// slot the row's key does not name (records.PanelKeyNamesSlot) is refused and
// changes nothing; an unknown id or a non-reviewer row is ErrDispatchNotFound.
func (s *Store) SetDispatchSlot(ctx context.Context, id int64, slot string) error {
	var key string
	err := s.pool.QueryRow(ctx, `SELECT dispatch_key FROM dispatches WHERE id = $1 AND dispatch_class(role) = 'reviewer'`, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: reslot dispatch %d: %w", id, err)
	}
	if !records.PanelKeyNamesSlot(key, slot) {
		return fmt.Errorf("store: reslot dispatch %d: key %q does not name slot %q", id, key, slot)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE dispatches SET slot = $2 WHERE id = $1 AND dispatch_class(role) = 'reviewer'`, id, slot); err != nil {
		return fmt.Errorf("store: reslot dispatch %d: %w", id, err)
	}
	return nil
}

// RekeyDispatch sets dispatch id's dispatch_key outright -- the repair for a
// row whose key's suffix expanded to nothing (kan-1009's self-review). A key
// another row of the run holds violates the run's key uniqueness and changes
// nothing.
func (s *Store) RekeyDispatch(ctx context.Context, id int64, key string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE dispatches SET dispatch_key = $2 WHERE id = $1`, id, key)
	if err != nil {
		return fmt.Errorf("store: rekey dispatch %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, id)
	}
	return nil
}

// FoldDispatch moves the diff base of drop -- an agentless row back-filled
// only to correct keep's -diff-base, before `dispatch end` took one -- onto
// keep, and deletes drop (kan-1008's self-review: rows 48 and 49). Both must
// be rows of one change under one session token, drop carrying a diff base
// and no agent id; anything else is ErrDispatchNotFound and changes nothing.
func (s *Store) FoldDispatch(ctx context.Context, keep, drop int64) error {
	var id int64
	err := s.pool.QueryRow(ctx, `
		WITH src AS (
			SELECT id, change_id, session_token, diff_base FROM dispatches
			WHERE id = $2 AND agent_id IS NULL AND diff_base IS NOT NULL
		), upd AS (
			UPDATE dispatches k SET diff_base = src.diff_base FROM src
			WHERE k.id = $1 AND k.id <> src.id AND k.change_id = src.change_id
			  AND k.session_token IS NOT DISTINCT FROM src.session_token
			RETURNING k.id
		)
		DELETE FROM dispatches d USING upd WHERE d.id = $2 RETURNING d.id
	`, keep, drop).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: fold %d into %d -- want two rows of one change and session token, %d agentless with a diff base", ErrDispatchNotFound, drop, keep, drop)
	}
	if err != nil {
		return fmt.Errorf("store: fold dispatch %d into %d: %w", drop, keep, err)
	}
	return nil
}

// InlineDispatchID returns the latest inline row recorded under
// (sessionToken, key) -- the row a `flow record dispatch backfill -agent-id
// inline` opened. No such row is (0, false, nil).
func (s *Store) InlineDispatchID(ctx context.Context, sessionToken, key string) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM dispatches
		WHERE session_token = $1 AND dispatch_key = $2 AND agent_id = 'inline'
		ORDER BY started_at DESC, id DESC
		LIMIT 1
	`, sessionToken, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: inline dispatch for key %q: %w", key, err)
	}
	return id, true, nil
}

// RestampDispatchEnd moves closed dispatch id's ended_at to t -- the repair
// for a row ended by hand long after the run that owned it died (kan-1099
// self-review, F11). An open row, an unknown id and a t before the row's
// started_at match nothing: ErrDispatchNotFound.
func (s *Store) RestampDispatchEnd(ctx context.Context, dispatchID int64, t time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches SET ended_at = $2
		WHERE id = $1 AND ended_at IS NOT NULL AND started_at <= $2
	`, dispatchID, t)
	if err != nil {
		return fmt.Errorf("store: restamp dispatch end %d: %w", dispatchID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, dispatchID)
	}
	return nil
}

// RestampInlineDispatch replaces an inline row's harvested "tokens" and
// "signals" with patch, keeping every other key but the write-once
// attributor's stale "apportioned" (kan-1099 self-review, F11) --
// RestampDispatch's replacement for a row whose agent is the parent itself,
// so agent_id is never changed. A row that is not inline is ErrDispatchNotFound and is
// left untouched.
func (s *Store) RestampInlineDispatch(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	if patch == nil {
		return ErrNilMetricsPatch
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches
		SET metrics = (metrics - 'tokens' - 'signals' - 'apportioned') || $2::jsonb
		WHERE id = $1 AND agent_id = 'inline'
	`, dispatchID, string(patch))
	if err != nil {
		return fmt.Errorf("store: restamp inline dispatch %d: %w", dispatchID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrDispatchNotFound, dispatchID)
	}
	if err := s.PriceDispatch(ctx, dispatchID); err != nil {
		return fmt.Errorf("store: restamp inline dispatch %d: price: %w", dispatchID, err)
	}
	return nil
}

// MarkDispatchesUnattributed stamps every dispatch recorded under token
// with the reason its session's cost could not be attributed --
// RecordSessionTokenGiveUp's dispatch-grain counterpart
// (0013_session_token_giveups.sql). Zero dispatches under token is not an
// error: a give-up can be recorded before any dispatch under that token
// was ever written.
//
// The stamp merges via the jsonb "||" operator, not jsonb_deep_add: || is a
// top-level, non-recursive merge, so it replaces the whole "unattributed"
// key wholesale while leaving "tokens" and every other sibling key
// untouched -- an existing tokens figure survives, exactly as it did under
// jsonb_deep_add, so a dispatch that was measured and then had its session
// given up is still not resolved by destroying the measurement.
// unattributed.candidates is a snapshot fact, not a delta: this method
// fires again on a retried give-up still ambiguous after a restart, and a
// repeat stamp with the same candidates count must leave it unchanged
// rather than summing it, which is exactly what jsonb_deep_add did instead
// (F18, review panel round 1) -- "||" is idempotent under an identical
// repeat stamp, and a later stamp with a different reason replaces the
// stale reason and candidates together rather than merging them.
//
// candidates is included in the payload only when positive -- it names how
// many sessions an ambiguous match was torn between, and is meaningless
// for a give-up that never found a candidate at all. A non-positive value
// omits the key entirely rather than writing a 0 that would read as a
// measurement.
func (s *Store) MarkDispatchesUnattributed(ctx context.Context, token, reason string, candidates int) error {
	unattributed := map[string]any{"reason": reason}
	if candidates > 0 {
		unattributed["candidates"] = candidates
	}
	patch, err := json.Marshal(map[string]any{"unattributed": unattributed})
	if err != nil {
		return fmt.Errorf("store: marshal unattributed patch for session token %s: %w", token, err)
	}

	if _, err := s.pool.Exec(ctx, `
		UPDATE dispatches SET metrics = metrics || $2::jsonb WHERE session_token = $1
	`, token, patch); err != nil {
		return fmt.Errorf("store: mark dispatches unattributed for session token %s: %w", token, err)
	}
	return nil
}

// MarkDispatchUnattributed is MarkDispatchesUnattributed for one row: it
// stamps dispatch id with reason, the same "||" patch, for a harvest give-up
// that holds the row rather than its session token. A row already carrying
// tokens is left alone -- its measurement is the answer, and a stamp there
// would only be a stale contradiction.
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

// ClosedUnmeasuredInlineRows returns sessionID's closed inline rows ended at
// or before before whose metrics carry neither tokens nor an unattributed
// stamp, ordered by (started_at, id): the settle pass's candidates read from
// the store, so a row settles whatever form its begin command took and after
// a restart (kan-1091's verifier rows begun through a shell function). The
// session binds as DispatchWindowsForSession binds it.
func (s *Store) ClosedUnmeasuredInlineRows(ctx context.Context, sessionID string, before time.Time) ([]harvest.InlineRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, COALESCE(d.session_token, ''), COALESCE(d.dispatch_key, ''), d.started_at, d.ended_at
		FROM dispatches d
		WHERE (d.session_id = $1 OR d.session_token IN (
			SELECT sr.session_token FROM stage_runs sr
			WHERE sr.session_id = $1 AND sr.session_token IS NOT NULL
		))
		  AND d.agent_id = 'inline'
		  AND d.ended_at IS NOT NULL AND d.ended_at <= $2
		  AND NOT (d.metrics ? 'tokens') AND NOT (d.metrics ? 'unattributed')
		ORDER BY d.started_at, d.id
	`, sessionID, before)
	if err != nil {
		return nil, fmt.Errorf("store: closed unmeasured inline rows for session %s: %w", sessionID, err)
	}
	defer rows.Close()
	var out []harvest.InlineRow
	for rows.Next() {
		var r harvest.InlineRow
		if err := rows.Scan(&r.ID, &r.SessionToken, &r.Key, &r.StartedAt, &r.EndedAt); err != nil {
			return nil, fmt.Errorf("store: closed unmeasured inline rows for session %s: scan: %w", sessionID, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: closed unmeasured inline rows for session %s: %w", sessionID, err)
	}
	return out, nil
}

// DispatchWindowsForSession returns every dispatch attributable to
// sessionID, as the harvest.DispatchWindow shape attribution needs and
// nothing more -- the dispatch-grain counterpart of the stage windows
// storeWindowSource resolves through QueryStageRuns (cmd/flowd/main.go).
//
// A dispatch names its session the same way a stage run does: by the
// literal session_token its dispatcher was running under, which is the
// dispatching session's token and not a token of the subagent's own -- a
// subagent's usage is written into its dispatcher's transcript, so that is
// the session whose records can ever fall inside this window. The token is
// bound to a session id on stage_runs alone (0008_stage_run_session_token.sql),
// by the harvester itself, so this reads the binding back from there
// rather than duplicating it onto dispatches: one fact, one place, and a
// dispatch recorded before its token bound becomes attributable the moment
// it does, with nothing to backfill.
//
// agent_id comes back on the window because attribution matches on it
// before it reaches the interval rule: two dispatches running concurrently
// against one session have overlapping intervals, and the identifier is
// the only thing that separates them. A NULL is read back as "", which
// means "the harness reported none" and never matches another absent id --
// bestDispatchWindow (internal/harvest/attribute.go) holds that rule, and
// this query's job is only to stop the column from being silently
// unavailable to it.
//
// The rows are ordered by (started_at, id), not by started_at alone.
// Several dispatches sharing one started_at is ordinary here -- a review
// panel dispatches its slots at once -- and with no secondary key which of
// the tied rows came back first was left to the plan, so a harvest cycle
// could resolve a tie one way and the next cycle the other. The id is the
// tie-break bestDispatchWindow states for itself, so the two agree rather
// than one of them depending on the other.
//
// A dispatch carrying no session token is not returned at all. There is no
// window to build for it -- nothing states which transcript its records
// would be in -- and inventing one would be exactly the guess this
// requirement exists to remove.
//
// A dispatch never closed is capped at its own stage run's end, where it
// carries one. Nothing sweeps a dispatch row, and the query crosses every
// stage run bound to the session, so an open window -- a begin whose end
// never came -- would otherwise contain every later record of the session,
// and an open inline window would take all of the parent's main-thread
// spend from then on. A dispatch cannot outlive the stage run it ran under.
//
// A row whose stage run is still open, or that has none -- one matched by
// its own session_id, a loop row, the inline row of a run that marks no
// stage, or one linked at its begin (dispatch_stage_run) to a run still
// open -- is capped instead at the next inline begin in the same session:
// a later run taking the main thread is the point the never-ended one
// stopped holding it. A begin under
// minInlineWindow after the row's own is no such successor but a sibling
// begun beside it -- the per-worktree inline verifier rows one Bash call
// begins together (skills/flow/verify-and-handoff.md, **Recording.**) --
// so it caps nothing; capping there left the earlier row a 30 ms window
// and gave the sibling every record of the run. With no such begin the
// window stays open.
//
// Returning harvest.DispatchWindow directly, rather than a store-local
// type an adapter converts, is what lets *store.Store satisfy
// harvest.DispatchWindowSource with no adapter at all (cmd/flowd asserts
// it at compile time). The dependency runs store -> harvest, which is the
// direction that keeps internal/harvest importing nothing from
// internal/store -- the property TestHarvestNeedsNoDatabase rests on.
func (s *Store) DispatchWindowsForSession(ctx context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.started_at, COALESCE(d.ended_at, sr.ended_at, (
			SELECT MIN(n.started_at) FROM dispatches n
			WHERE n.session_id = d.session_id
			  AND n.agent_id = 'inline' AND n.id <> d.id
			  AND n.started_at >= d.started_at + $2::float8 * interval '1 second'
		)), d.agent_id, (d.metrics -> 'tokens') IS NOT NULL
		FROM dispatches d
		LEFT JOIN stage_runs sr ON sr.id = d.stage_run_id
		WHERE d.session_id = $1 OR d.session_token IN (
			SELECT sr.session_token FROM stage_runs sr
			WHERE sr.session_id = $1 AND sr.session_token IS NOT NULL
		)
		ORDER BY d.started_at, d.id
	`, sessionID, minInlineWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("store: dispatch windows for session %s: %w", sessionID, err)
	}
	defer rows.Close()

	var out []harvest.DispatchWindow
	for rows.Next() {
		var agentID *string
		var w harvest.DispatchWindow
		if err := rows.Scan(&w.DispatchID, &w.StartedAt, &w.EndedAt, &agentID, &w.Measured); err != nil {
			return nil, fmt.Errorf("store: dispatch windows for session %s: scan: %w", sessionID, err)
		}
		w.AgentID = derefOrEmpty(agentID)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: dispatch windows for session %s: %w", sessionID, err)
	}
	return out, nil
}

// DispatchWindowsForAgent returns every dispatch row recorded with agentID,
// ordered by (started_at, id) -- the agent-keyed counterpart of
// DispatchWindowsForSession above. One resumed agent shares its agentId
// across several dispatch rows (the conductor and per-task fix rounds do
// exactly that), and the agent-file attribution pass
// (internal/harvest's attributeAgentFileRecords) splits that agent's
// transcript usage among its own rows by this order.
//
// The ordering and the empty-agentId filter are the same rules the session
// query carries: (started_at, id) because seconds-resolution hand-typed
// starts make exact ties ordinary, and an empty agent_id means "not
// reported" and never matches a lookup -- including an empty one, which
// this query's caller can never make, the filter keeping the rule true at
// the store regardless.
//
// The window shape and the direct harvest.DispatchWindow return follow the
// session query's own reasoning: *store.Store satisfies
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

// StampDispatchAgent fills an empty agent_id on the dispatch row the
// (sessionToken, key) pair names -- KAN-322's automatic capture of the id
// the harness reports in a launch's own tool result. The caller is the
// harvester, which reads that tool result out of the parent transcript
// the dispatch itself was recorded from, so the row is identified by the
// two literals its begin command carried and by nothing else: no
// session-id resolution, no window inference, no change name.
//
// IT FILLS ONLY AN EMPTY COLUMN. A begin that carried -agent-id, or an
// end that supplied one, recorded what the harness reported by hand --
// recorded intent -- and this call never overwrites it: the WHERE clause
// requires COALESCE(agent_id, ”) = ”, so a row already named is
// untouchable here and the method reports false rather than restamping.
// That is also what makes the stamp idempotent under the harvester's own
// failure modes: a replayed batch, a doubled launch line, or a second
// daemon racing the first all land on an already-filled row and change
// nothing.
//
// The agent id is stored verbatim -- never normalised, never validated
// against a shape this package does not own. A launch naming a row that
// does not exist (a begin still sitting in a journal, a mention-shaped
// command the pairing should have refused, a token this store never
// heard) affects no row and reports false: silence, not an error, because
// there is nothing to retry and nothing the caller could do with one.
//
// The bool is rows-affected, and it exists for the watcher's log: a true
// return is the ordinary case, a false one the three ordinary cases above
// -- nothing stamps, and no warning is owed either way.
func (s *Store) StampDispatchAgent(ctx context.Context, sessionToken, key, agentID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE dispatches d
		SET agent_id = $3
		WHERE d.session_token = $1 AND d.dispatch_key = $2
		  AND COALESCE(d.agent_id, '') = ''
	`, sessionToken, key, agentID)
	if err != nil {
		return false, fmt.Errorf("store: stamp dispatch agent for key %q: %w", key, err)
	}
	return tag.RowsAffected() > 0, nil
}

// DispatchStartedAt reads the started_at of the latest row recorded under
// (sessionToken, key) -- harvest.DispatchAgentStamper's anchor for a lone
// begin. found is false, with a nil error, while no such row exists.
func (s *Store) DispatchStartedAt(ctx context.Context, sessionToken, key string) (time.Time, bool, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT started_at FROM dispatches
		WHERE session_token = $1 AND dispatch_key = $2
		ORDER BY started_at DESC, id DESC
		LIMIT 1
	`, sessionToken, key).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: dispatch started_at for key %q: %w", key, err)
	}
	return at, true, nil
}

// DispatchEndedAt reads the id, ended_at and agent id of the latest row
// recorded under (sessionToken, key) -- harvest.DispatchAgentStamper's
// answer to the settle pass. endedAt is zero while the row is open, and
// found is false, with a nil error, while no such row exists.
func (s *Store) DispatchEndedAt(ctx context.Context, sessionToken, key string) (int64, time.Time, string, bool, error) {
	var (
		id      int64
		endedAt *time.Time
		agentID string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, ended_at, COALESCE(agent_id, '') FROM dispatches
		WHERE session_token = $1 AND dispatch_key = $2
		ORDER BY started_at DESC, id DESC
		LIMIT 1
	`, sessionToken, key).Scan(&id, &endedAt, &agentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, "", false, nil
	}
	if err != nil {
		return 0, time.Time{}, "", false, fmt.Errorf("store: dispatch ended_at for key %q: %w", key, err)
	}
	if endedAt == nil {
		return id, time.Time{}, agentID, true, nil
	}
	return id, *endedAt, agentID, true, nil
}

// MarkDispatchInline sets agent_id to inline on row id when it names no
// agent, reporting whether it did -- flowd restamp-dispatch's repair for
// an inline row begun without -agent-id inline. A row naming an agent is
// never touched.
func (s *Store) MarkDispatchInline(ctx context.Context, id int64) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE dispatches SET agent_id = 'inline' WHERE id = $1 AND COALESCE(agent_id, '') = ''`, id)
	if err != nil {
		return false, fmt.Errorf("store: mark dispatch %d inline: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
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
// time pairing is needed. A row already carrying an agent is never touched.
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
			ORDER BY d.started_at DESC, d.id DESC
			LIMIT 1
		)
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
	mutations, err := readPanelMutations(ctx, tx, changeID)
	if err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: %w", projectKey, change, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return records.Run{}, fmt.Errorf("store: run record for %s/%s: commit: %w", projectKey, change, err)
	}

	return records.Run{Change: change, Dispatches: dispatches, Findings: findings,
		Passes: passes, Mutations: mutations}, nil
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

// DropPass deletes one panel_passes row by id -- the repair for a pass line
// recorded twice before RecordPass dropped identical notes (kan-1040). An
// unknown id is an error and changes nothing.
func (s *Store) DropPass(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM panel_passes WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("store: drop pass %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: drop pass %d: no such pass", id)
	}
	return nil
}

// DropMutation deletes one panel_mutations row by id -- the repair for a
// proof recorded for a fix that never ran (kan-1046 self-review, 1d). An
// unknown id is an error and changes nothing.
func (s *Store) DropMutation(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM panel_mutations WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("store: drop mutation %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: drop mutation %d: no such mutation", id)
	}
	return nil
}

// RecordMutation records one fix-mutation: line of the fix round's
// mutation proof -- the path, what was mutated, and the test that failed
// (or, on the contract's exemption form, mutated "none" and test carrying
// the reason). Append-only and Round-scoped like RecordPass; the
// fix-mutations-total count is the round's own row count and is rendered,
// never stored. An unknown (projectKey, change) pair is ErrChangeNotFound.
func (s *Store) RecordMutation(ctx context.Context, projectKey, change string, in records.Mutation) (records.Mutation, error) {
	var out records.Mutation
	err := s.pool.QueryRow(ctx, `
		INSERT INTO panel_mutations (change_id, round, path, mutated, test)
		SELECT c.id, $3, $4, $5, $6
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		RETURNING id, round, path, mutated, test
	`, projectKey, change, in.Round, in.Path, in.Mutated, in.Test).
		Scan(&out.ID, &out.Round, &out.Path, &out.Mutated, &out.Test)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Mutation{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Mutation{}, fmt.Errorf("store: record mutation for %s/%s: %w", projectKey, change, err)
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

// readPanelMutations is readPanelPasses' mutation-proof counterpart: a
// change's fix-mutation rows in (round, id) order, same transaction.
func readPanelMutations(ctx context.Context, tx pgx.Tx, changeID int64) ([]records.Mutation, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, round, path, mutated, test
		FROM panel_mutations
		WHERE change_id = $1
		ORDER BY round, id
	`, changeID)
	if err != nil {
		return nil, fmt.Errorf("read panel mutations: %w", err)
	}
	defer rows.Close()

	var out []records.Mutation
	for rows.Next() {
		var m records.Mutation
		if err := rows.Scan(&m.ID, &m.Round, &m.Path, &m.Mutated, &m.Test); err != nil {
			return nil, fmt.Errorf("read panel mutations: scan: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read panel mutations: %w", err)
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
		SELECT f.change_id, f.ref, d.seq, f.round, f.slot, f.severity, f.location, f.note, f.status, f.deferral_category, f.reproducer,
		       f.supersedes, f.regression_of, fp.pattern, f.task_id
		FROM findings f
		LEFT JOIN dispatches d ON d.id = f.dispatch_id
		LEFT JOIN finding_patterns fp ON fp.change_id = f.change_id AND fp.finding_ref = f.ref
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
			regression  *string
			category    *string
			pattern     *string
			taskID      *string
		)
		if err := rows.Scan(&changeID, &f.Ref, &dispatchSeq, &f.Round, &f.Slot, &f.Severity, &location,
			&f.Note, &f.Status, &category, &reproducer, &supersedes, &regression, &pattern, &taskID); err != nil {
			return nil, fmt.Errorf("read findings: scan: %w", err)
		}
		f.DispatchSeq = dispatchSeq
		f.Location = derefOrEmpty(location)
		f.Reproducer = derefOrEmpty(reproducer)
		f.Category = derefOrEmpty(category)
		f.Supersedes = derefOrEmpty(supersedes)
		f.RegressionOf = derefOrEmpty(regression)
		f.Pattern = derefOrEmpty(pattern)
		f.TaskID = derefOrEmpty(taskID)
		out[changeID] = append(out[changeID], f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read findings: %w", err)
	}
	return out, nil
}

// verdictColumns is the column list every read of a guard_verdicts row
// selects, in the order scanVerdictRow scans them -- the same
// one-list-shared-by-every-reader shape dispatchColumns gives insertDispatch,
// EndDispatch and readDispatches. Callers reading through a join qualify it
// with qualifiedVerdictColumns; FlagVerdictFalsePositive's UPDATE has only
// one table in scope and uses it bare.
const verdictColumns = `id, guard, worktree, verdict, recorded_at,
	          false_positive, false_positive_reason, flagged_at`

// qualifiedVerdictColumns is verdictColumns with every name qualified by
// alias, for RecordVerdict's and ListVerdicts' joins -- the same reasoning
// qualifiedDispatchColumns carries.
func qualifiedVerdictColumns(alias string) string {
	cols := strings.Split(verdictColumns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// scanVerdictRow decodes one row of verdictColumns, plus a change name
// joined in ahead of it, into a records.Verdict.
func scanVerdictRow(row dispatchRowScanner) (records.Verdict, error) {
	var (
		v      records.Verdict
		change string
		reason *string
	)
	if err := row.Scan(
		&change, &v.ID, &v.Guard, &v.Worktree, &v.Verdict, &v.RecordedAt,
		&v.FalsePositive, &reason, &v.FlaggedAt,
	); err != nil {
		return records.Verdict{}, err
	}
	v.Change = change
	v.FalsePositiveReason = derefOrEmpty(reason)
	return v, nil
}

// RecordVerdict records one guard's verdict against a change and worktree.
// Unlike RecordDispatch it allocates no seq and dedups on nothing: a guard
// that runs the same check twice (retried by an operator, or re-entered
// mid-flight) is two distinct verdicts, not one replayed write, so every
// call inserts a new row.
//
// RecordedAt is the caller's own timestamp, exactly as in.StartedAt is on
// RecordDispatch -- the CLI stamps time.Now() before the call, rather than
// this method defaulting it, so a journalled write replayed later still
// carries the moment the guard actually ran rather than the moment the
// journal was drained.
//
// An unknown (projectKey, change) pair is ErrChangeNotFound, the same
// sentinel RecordDispatch returns for the same shape of failure.
func (s *Store) RecordVerdict(ctx context.Context, projectKey, change string, in records.Verdict) (records.Verdict, error) {
	row := s.pool.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO guard_verdicts (change_id, guard, worktree, verdict, recorded_at)
			SELECT c.id, $3, $4, $5, $6
			FROM changes c
			WHERE c.project_key = $1 AND c.name = $2
			RETURNING `+verdictColumns+`
		)
		SELECT $2, `+qualifiedVerdictColumns("ins")+`
		FROM ins
	`, projectKey, change, in.Guard, in.Worktree, in.Verdict, in.RecordedAt)

	out, err := scanVerdictRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Verdict{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Verdict{}, fmt.Errorf("store: record verdict for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// FlagVerdictFalsePositive marks the most recent verdict a change recorded
// for the named guard as a false positive, with the operator's reason.
//
// "The most recent one" is deliberate -- see design.md's
// flag-latest-verdict decision -- because the operator at the gate has no
// row id to name: they know the change, the guard and their own
// adjudication, and the newest verdict for that pair is always the one the
// gate just showed them.
//
// Re-flagging the same row is not an error: it overwrites reason and
// flagged_at, so an operator correcting their own wording does not have to
// go through a store-side unflag first.
//
// A (change, guard) pair the store holds no verdict for is
// ErrDispatchNotFound -- not a new sentinel, but a reuse of the one
// EndDispatch already returns for "no row answers to this key", since a
// flag naming no verdict is the same shape of failure: an operator, or a
// guard's advisory call, pointing at a row that never existed.
func (s *Store) FlagVerdictFalsePositive(ctx context.Context, projectKey, change string, in records.VerdictFlag) (records.Verdict, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE guard_verdicts gv
		SET false_positive = true, false_positive_reason = $4, flagged_at = now()
		WHERE gv.id = (
			SELECT gv2.id
			FROM guard_verdicts gv2
			JOIN changes c ON c.id = gv2.change_id
			WHERE c.project_key = $1 AND c.name = $2 AND gv2.guard = $3
			ORDER BY gv2.recorded_at DESC, gv2.id DESC
			LIMIT 1
		)
		RETURNING `+verdictColumns+`
	`, projectKey, change, in.Guard, in.Reason)

	out, err := scanFlaggedVerdictRow(row, change)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Verdict{}, fmt.Errorf("%w: verdict for guard %q in %s/%s", ErrDispatchNotFound, in.Guard, projectKey, change)
		}
		return records.Verdict{}, fmt.Errorf("store: flag verdict false positive for %s/%s guard %q: %w", projectKey, change, in.Guard, err)
	}
	return out, nil
}

// UnflagVerdict clears the false-positive flag, reason and flagged_at of the
// verdict with the given row id -- the repair for a flag that landed on the
// wrong row (kan-1003: verdict 646). An id no row has is ErrDispatchNotFound.
func (s *Store) UnflagVerdict(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE guard_verdicts
		SET false_positive = false, false_positive_reason = NULL, flagged_at = NULL
		WHERE id = $1
	`, id)
	if err != nil {
		return fmt.Errorf("store: unflag verdict %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: verdict %d", ErrDispatchNotFound, id)
	}
	return nil
}

// scanFlaggedVerdictRow decodes a verdictColumns row that carries no joined
// change name of its own -- FlagVerdictFalsePositive's UPDATE ... RETURNING
// already knows the change from its caller, unlike a read that joins it in.
func scanFlaggedVerdictRow(row dispatchRowScanner, change string) (records.Verdict, error) {
	var (
		v      records.Verdict
		reason *string
	)
	if err := row.Scan(
		&v.ID, &v.Guard, &v.Worktree, &v.Verdict, &v.RecordedAt,
		&v.FalsePositive, &reason, &v.FlaggedAt,
	); err != nil {
		return records.Verdict{}, err
	}
	v.Change = change
	v.FalsePositiveReason = derefOrEmpty(reason)
	return v, nil
}

// ListVerdicts reads a project's guard verdicts, newest first. guard == ""
// means every guard; falsePositiveOnly restricts to rows an operator has
// flagged. The two filters compose independently, since the guard prompt
// in flow-guard check-unfinished-work's advisory line needs exactly "this guard,
// flagged only" while a future per-project view would want "every guard,
// flagged only".
func (s *Store) ListVerdicts(ctx context.Context, projectKey, guard string, falsePositiveOnly bool) ([]records.Verdict, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.name, `+qualifiedVerdictColumns("gv")+`
		FROM guard_verdicts gv
		JOIN changes c ON c.id = gv.change_id
		WHERE c.project_key = $1
		  AND ($2 = '' OR gv.guard = $2)
		  AND (NOT $3 OR gv.false_positive)
		ORDER BY gv.recorded_at DESC, gv.id DESC
	`, projectKey, guard, falsePositiveOnly)
	if err != nil {
		return nil, fmt.Errorf("store: list verdicts for %s: %w", projectKey, err)
	}
	defer rows.Close()

	var out []records.Verdict
	for rows.Next() {
		v, err := scanVerdictRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list verdicts for %s: scan: %w", projectKey, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list verdicts for %s: %w", projectKey, err)
	}
	return out, nil
}

// substitutionColumns is the column list every read of a guard_substitutions
// row selects, in the order scanSubstitutionRow scans them.
// ListSubstitutions qualifies it with qualifiedSubstitutionColumns;
// RecordSubstitution's INSERT ... RETURNING, with changes joined in for the
// name, qualifies it too.
const substitutionColumns = `id, guard, shape, substitution, recorded_at`

// qualifiedSubstitutionColumns is substitutionColumns with every name
// qualified by alias, for the joins -- the same reasoning
// qualifiedVerdictColumns carries.
func qualifiedSubstitutionColumns(alias string) string {
	cols := strings.Split(substitutionColumns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// scanSubstitutionRow decodes one row of substitutionColumns, plus a change
// name joined in ahead of it, into a records.Substitution.
func scanSubstitutionRow(row dispatchRowScanner) (records.Substitution, error) {
	var (
		s      records.Substitution
		change string
	)
	if err := row.Scan(&change, &s.ID, &s.Guard, &s.Shape, &s.Substitution, &s.RecordedAt); err != nil {
		return records.Substitution{}, err
	}
	s.Change = change
	return s, nil
}

// RecordSubstitution records one guard hand-substitution against a change:
// which guard could not be run, on which project topology, and what
// substitution was used instead (KAN-417). Like RecordVerdict it allocates
// no seq and dedups on nothing: a guard hand-substituted five times in one
// run is five rows of evidence, never one replayed write, so every call
// inserts a new row.
//
// RecordedAt is the caller's own timestamp, exactly as on RecordVerdict --
// the CLI stamps time.Now() before the call, so a journalled write replayed
// later still carries the moment the substitution actually happened rather
// than the moment the journal was drained.
//
// An unknown (projectKey, change) pair is ErrChangeNotFound, the same
// sentinel RecordVerdict returns for the same shape of failure.
func (s *Store) RecordSubstitution(ctx context.Context, projectKey, change string, in records.Substitution) (records.Substitution, error) {
	row := s.pool.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO guard_substitutions (change_id, guard, shape, substitution, recorded_at)
			SELECT c.id, $3, $4, $5, $6
			FROM changes c
			WHERE c.project_key = $1 AND c.name = $2
			RETURNING `+substitutionColumns+`
		)
		SELECT $2, `+qualifiedSubstitutionColumns("ins")+`
		FROM ins
	`, projectKey, change, in.Guard, in.Shape, in.Substitution, in.RecordedAt)

	out, err := scanSubstitutionRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.Substitution{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.Substitution{}, fmt.Errorf("store: record substitution for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// ListSubstitutions reads a project's guard substitutions, newest first.
// guard == "" means every guard; shape == "" means every topology. The two
// filters compose independently, mirroring ListVerdicts' own pair.
func (s *Store) ListSubstitutions(ctx context.Context, projectKey, guard, shape string) ([]records.Substitution, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.name, `+qualifiedSubstitutionColumns("gs")+`
		FROM guard_substitutions gs
		JOIN changes c ON c.id = gs.change_id
		WHERE c.project_key = $1
		  AND ($2 = '' OR gs.guard = $2)
		  AND ($3 = '' OR gs.shape = $3)
		ORDER BY gs.recorded_at DESC, gs.id DESC
	`, projectKey, guard, shape)
	if err != nil {
		return nil, fmt.Errorf("store: list substitutions for %s: %w", projectKey, err)
	}
	defer rows.Close()

	var out []records.Substitution
	for rows.Next() {
		v, err := scanSubstitutionRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list substitutions for %s: scan: %w", projectKey, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list substitutions for %s: %w", projectKey, err)
	}
	return out, nil
}

// verifyRunColumns is the column list every read of a verify_runs row
// selects, in the order scanVerifyRun scans them.
const verifyRunColumns = `id, kind, label, seconds, tests, failed, exit_code, flaky, recorded_at`

func scanVerifyRun(row dispatchRowScanner) (records.VerifyRun, error) {
	var v records.VerifyRun
	err := row.Scan(&v.ID, &v.Kind, &v.Label, &v.Seconds, &v.Tests, &v.Failed, &v.ExitCode, &v.Flaky, &v.RecordedAt)
	return v, err
}

// RecordVerifyRun records one verify run against a change; every call
// inserts a new row. An unknown (projectKey, change) pair is
// ErrChangeNotFound.
func (s *Store) RecordVerifyRun(ctx context.Context, projectKey, change string, in records.VerifyRun) (records.VerifyRun, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO verify_runs (change_id, kind, label, seconds, tests, failed, exit_code, flaky, recorded_at)
		SELECT c.id, $3, $4, $5, $6, $7, $8, $10, $9
		FROM changes c
		WHERE c.project_key = $1 AND c.name = $2
		RETURNING `+verifyRunColumns,
		projectKey, change, in.Kind, in.Label, in.Seconds, in.Tests, in.Failed, in.ExitCode, in.RecordedAt, in.Flaky)
	out, err := scanVerifyRun(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return records.VerifyRun{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, change)
		}
		return records.VerifyRun{}, fmt.Errorf("store: record verify run for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// ListVerifyRuns reads a change's verify runs, oldest first. An unknown
// (projectKey, change) pair reads as no runs.
func (s *Store) ListVerifyRuns(ctx context.Context, projectKey, change string) ([]records.VerifyRun, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT v.id, v.kind, v.label, v.seconds, v.tests, v.failed, v.exit_code, v.flaky, v.recorded_at
		FROM verify_runs v
		JOIN changes c ON c.id = v.change_id
		WHERE c.project_key = $1 AND c.name = $2
		ORDER BY v.recorded_at, v.id
	`, projectKey, change)
	if err != nil {
		return nil, fmt.Errorf("store: list verify runs for %s/%s: %w", projectKey, change, err)
	}
	defer rows.Close()
	var out []records.VerifyRun
	for rows.Next() {
		v, err := scanVerifyRun(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list verify runs for %s/%s: scan: %w", projectKey, change, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list verify runs for %s/%s: %w", projectKey, change, err)
	}
	return out, nil
}

// incidentColumns is the column list every read of an incidents row
// selects, in the order scanIncidentRow scans them. ListIncidents qualifies
// it with qualifiedIncidentColumns; RecordIncident's plain INSERT ...
// RETURNING, with only one table in scope, uses it bare.
const incidentColumns = `id, guard, symptom, recovery, minutes_lost, occurred_at`

// qualifiedIncidentColumns is incidentColumns with every name qualified by
// alias, for ListIncidents' join -- the same reasoning
// qualifiedDispatchColumns carries.
func qualifiedIncidentColumns(alias string) string {
	cols := strings.Split(incidentColumns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// scanIncidentRow decodes one row of incidentColumns, plus a change name
// (possibly absent) joined in ahead of it, into a records.Incident.
func scanIncidentRow(row dispatchRowScanner) (records.Incident, error) {
	var (
		i      records.Incident
		change *string
	)
	if err := row.Scan(
		&change, &i.ID, &i.Guard, &i.Symptom, &i.Recovery, &i.MinutesLost, &i.OccurredAt,
	); err != nil {
		return records.Incident{}, err
	}
	i.Change = derefOrEmpty(change)
	return i, nil
}

// RecordIncident records one per-project incident: a guard, what went
// wrong, the recovery taken and how many minutes it cost.
//
// in.Change, when non-empty, must name a change the project already holds
// -- an unknown name is ErrChangeNotFound, the same sentinel RecordDispatch
// returns for the same shape of failure -- and resolves to change_id. Left
// empty, change_id is NULL: an incident can be recorded against a project
// with no change in flight, or after the change that produced it has
// archived, which is why incidents carries project_key of its own rather
// than deriving it through a change the way guard_verdicts does.
//
// in.OccurredAt left at the zero time takes the column's own now() default
// rather than storing the zero time literally, so a hand-written incident
// that omits it is stamped with when it was actually recorded.
func (s *Store) RecordIncident(ctx context.Context, projectKey string, in records.Incident) (records.Incident, error) {
	var changeID *int64
	if in.Change != "" {
		if err := s.pool.QueryRow(ctx,
			`SELECT id FROM changes WHERE project_key = $1 AND name = $2`,
			projectKey, in.Change,
		).Scan(&changeID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return records.Incident{}, fmt.Errorf("%w: %s/%s", ErrChangeNotFound, projectKey, in.Change)
			}
			return records.Incident{}, fmt.Errorf("store: resolve change for incident in %s: %w", projectKey, err)
		}
	}

	var occurredAt *time.Time
	if !in.OccurredAt.IsZero() {
		occurredAt = &in.OccurredAt
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO incidents (project_key, change_id, guard, symptom, recovery, minutes_lost, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, now()))
		RETURNING `+incidentColumns+`
	`, projectKey, changeID, in.Guard, in.Symptom, in.Recovery, in.MinutesLost, occurredAt)

	var out records.Incident
	if err := row.Scan(&out.ID, &out.Guard, &out.Symptom, &out.Recovery, &out.MinutesLost, &out.OccurredAt); err != nil {
		return records.Incident{}, fmt.Errorf("store: record incident for %s: %w", projectKey, err)
	}
	out.Change = in.Change
	return out, nil
}

// ListIncidents reads a project's incidents, newest first.
func (s *Store) ListIncidents(ctx context.Context, projectKey string) ([]records.Incident, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.name, `+qualifiedIncidentColumns("i")+`
		FROM incidents i
		LEFT JOIN changes c ON c.id = i.change_id
		WHERE i.project_key = $1
		ORDER BY i.occurred_at DESC, i.id DESC
	`, projectKey)
	if err != nil {
		return nil, fmt.Errorf("store: list incidents for %s: %w", projectKey, err)
	}
	defer rows.Close()

	var out []records.Incident
	for rows.Next() {
		i, err := scanIncidentRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list incidents for %s: scan: %w", projectKey, err)
		}
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list incidents for %s: %w", projectKey, err)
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
