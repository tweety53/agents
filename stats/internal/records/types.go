// Package records holds the wire shape of a change's derived run record --
// every subagent dispatch and every review-panel finding -- shared by the
// store, the API, the client and (from this change's renderer) the Markdown
// rendering. It holds data and rendering, nothing else, and imports only
// the standard library so that every layer above can depend on it without
// dragging a database or an HTTP client with it.
package records

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Dispatch is one recorded subagent dispatch: the SDD ledger's row, the
// task -> commit -> model record and the per-dispatch cost bag, which are
// three views of the same row rather than three records.
//
// ID is the row's own identifier, allocated by the store and returned on
// the recorded row. It is what MergeDispatchMetrics is keyed by, so the
// harvester's attribution pass can name the row it is merging into without
// a query of its own; a caller that has not recorded the dispatch yet
// leaves it zero.
//
// Seq is the dispatch's append order within its change, allocated by the
// store rather than supplied by the caller; a value sent on the way in is
// ignored and the allocated one comes back. Seq, not ID, is the identifier
// a rendered record and a finding's own DispatchSeq refer to: it is stable
// per change and readable, where the row id is the store's private
// bookkeeping.
//
// Key is the dispatcher's own label for this dispatch, unique within the
// run its SessionToken names. It is what makes recording a dispatch
// idempotent and what DispatchEnd closes the row by, and both properties
// need the same thing of it: a value a *re-run* reproduces exactly. The
// caller writes it as a literal, so a write re-run after a lost response
// arrives carrying the identical key and updates the row the first attempt
// inserted rather than inserting a second row for one logical dispatch.
// Seq cannot serve this purpose -- the store allocates it, so a caller
// whose response was lost has never seen one.
//
// An empty Key is "not labelled": the store's uniqueness is enforced over
// (change, session token, key), and SQL's NULLs-distinct rule means an
// unlabelled row conflicts with nothing, including another unlabelled
// row. Such a row can be inserted but never deduplicated and never closed
// by DispatchEnd, which is why `flow record dispatch begin` requires
// the flag.
//
// AgentID is the harness's own identifier for the subagent this dispatch
// dispatched, where the harness exposes one. It is what separates two
// dispatches whose attribution intervals overlap -- a review panel's
// slots, dispatched at once against one session -- since the interval
// alone cannot say which of them a record inside the overlap belongs to.
//
// It is optional, and its absence is ordinary rather than degraded:
// a harness that exposes no such identifier records every dispatch
// without one, and
// attribution falls back to the interval rule, which remains correct for
// dispatches that do not overlap. An absent value is "" and means "not
// reported"; it never matches another absent value.
//
// Model is recorded intent, written by the dispatcher -- the literal
// `unknown (agent-defined)` where a slot resolves its own model from an
// agent definition the dispatcher cannot read, never a plausible-looking
// slug. Metrics is derived instead: the harvester attributes it from the
// harness transcript afterwards, so no agent is ever asked to report its
// own token consumption.
//
// Effort is recorded intent too, but unlike Model it can never be
// handshaken back from the dispatched role -- a model cannot report its
// own effort -- so it carries only what the dispatcher itself set:
// `low`, `medium`, `high`, or `default` where none was set.
//
// SessionID is the harness session the begin ran in, from
// CLAUDE_CODE_SESSION_ID. It binds the row to its
// session where no stage run carries SessionToken -- a fix run that marks
// no stage -- so an inline row still takes the parent's main-thread usage
// (KAN-967). It is written at begin and never read back.
type Dispatch struct {
	ID         int64  `json:"id"`
	AgentID    string `json:"agentId,omitempty"`
	Seq        int    `json:"seq"`
	Key        string `json:"key,omitempty"`
	StageRunID *int64 `json:"stageRunId,omitempty"`
	TaskID     string `json:"taskId,omitempty"`
	Role       string `json:"role"`
	Slot       string `json:"slot,omitempty"`
	Model      string `json:"model"`
	Effort     string `json:"effort,omitempty"`
	CommitSHA  string `json:"commitSha,omitempty"`
	// Supersedes is begin-only input, never a column: the agent id of a
	// stopped attempt whose row, ended aborted under Key, moves to
	// <Key>-stopped-<seq> so this begin records the restart as its own row.
	Supersedes string `json:"supersedes,omitempty"`
	// Request is the /flow-interactive request an operator-asked dispatch
	// ran for (-request); nil on every other row (kan-1081 self-review, F5).
	Request      *int            `json:"request,omitempty"`
	Outcome      string          `json:"outcome,omitempty"`
	Cause        string          `json:"cause,omitempty"`
	SessionToken string          `json:"sessionToken,omitempty"`
	SessionID    string          `json:"sessionId,omitempty"`
	StartedAt    time.Time       `json:"startedAt"`
	EndedAt      *time.Time      `json:"endedAt,omitempty"`
	Metrics      json.RawMessage `json:"metrics,omitempty"`
	// Retimed is the audit a retime of the row leaves; nil on a row never
	// retimed.
	Retimed *Retime `json:"retimed,omitempty"`
	// TimeSplit is the agent transcript's harvest.TimeSplit inside the
	// row's window, as stored in time_split (0001_schema.sql);
	// nil where none was stored.
	TimeSplit json.RawMessage `json:"timeSplit,omitempty"`
}

// Retime is a retimed dispatch row's audit (decision retime-jsonb-drop-old):
// Reason and At are the latest retime's; StartedAt and EndedAt the instants
// the first retime replaced, kept across later retimes.
type Retime struct {
	Reason    string     `json:"reason"`
	At        time.Time  `json:"at"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
}

// DispatchEnd is the closing half of a dispatch's record: the three facts
// that are knowable only once the dispatch has finished, plus the identity
// of the row they close.
//
// A dispatch is recorded in two calls, not one. The row has to exist while
// the dispatch is still running, because the harvester commits its
// transcript offset every few seconds and never re-reads past it: usage
// harvested before the row existed has no window to be attributed to, and
// is dropped or credited to an unrelated earlier dispatch. So `begin`
// writes what is known at the start and `end` writes what is known at the
// close -- see the `dispatch-begin-and-end` decision in this change's
// design.md.
//
// The row is named by SessionToken and Key rather than by Seq, for the
// reason Dispatch.Key gives: a `begin` whose response was lost never
// returned a seq to the caller, and an end that could not name its row
// would leave the window open forever.
//
// EndedAt names when the dispatch ended. A zero value is stamped by
// ApplyDispatchEnd at the moment the row is closed -- the caller-typed
// instant was an agent's approximation of the clock (KAN-324) -- and a
// supplied value is kept exactly as it arrived.
// It is never NULL on a stored row: an open window (a NULL ended_at) goes
// on claiming later usage, so a dispatch that never closes keeps stealing
// its successors' tokens.
//
// AgentID may be recorded here instead of at Dispatch.AgentID's own opening
// call: on Claude Code the harness reports a subagent's identifier only
// once the dispatch has actually launched, so `begin` cannot always carry
// it. It is optional for the same reason it is optional on Dispatch, and an
// EMPTY AgentID means "not given here", never "clear the one begin
// recorded" -- ApplyDispatchEnd's implementations set the column only when
// this is non-empty, so an end that omits it leaves whatever begin already
// captured untouched. A NON-EMPTY AgentID that names a different identifier
// than begin recorded overwrites it: end's value wins on conflict.
//
// Cause is why an outcome of `blocked` happened, one of the closed set
// `environment`, `test-failure`, `missing-fixture` the CLI validates. It is
// meaningful only beside a blocked outcome, and it follows the outcome's
// own last-write-wins semantics -- an end that records another outcome with
// no cause clears it -- so a row never keeps claiming a block its outcome
// no longer reports (KAN-510).
//
// Tokens is the usage the caller reports for a same-session (inline)
// dispatch (KAN-525). Where the harness writes a transcript, the harvester
// credits an `inline` row with the parent's main-thread usage inside its
// window; on a harness that writes none, a dispatch that ran in the parent
// session itself -- an inline implementer -- would
// otherwise carry an empty bag and read "not measured" forever, and the
// caller, which did the work, reports it here at close. It is optional
// and nil means "not reported": the ordinary case for every subagent
// dispatch, whose figures still come from the transcript. The figures are
// the caller's own statement, never verified here -- the store stamps the
// row so a rendered ledger can say whose statement a token line is.
type DispatchEnd struct {
	SessionToken string `json:"sessionToken"`
	Key          string `json:"key"`
	// Request names which /flow-interactive request's row under Key ends,
	// as Dispatch.Request: one key holds a row per request. Nil ends the
	// row whose agent is AgentID, else the open one, else the latest.
	Request   *int         `json:"request,omitempty"`
	CommitSHA string       `json:"commitSha,omitempty"`
	Outcome   string       `json:"outcome,omitempty"`
	Cause     string       `json:"cause,omitempty"`
	EndedAt   time.Time    `json:"endedAt"`
	AgentID   string       `json:"agentId,omitempty"`
	Tokens    *TokenReport `json:"tokens,omitempty"`
	// CommitAt is the commit's committer time, as the CLI read it.
	CommitAt *time.Time `json:"commitAt,omitempty"`
	// ReEnd lets EndDispatch overwrite a closed row's ended_at. Only
	// api.ApplyDispatchEndAt sets it, on its transcript restamp; no HTTP
	// body can (kan-1044 self-review, F1-a).
	ReEnd bool `json:"-"`
	// StartedAt is an inline row's start the CLI derived from the commits,
	// as the back-fill does; the store moves an inline row's start to it
	// when it is earlier, never later (kan-1044 self-review, F1-b).
	StartedAt *time.Time `json:"startedAt,omitempty"`
}

// TokenReport is the token usage a caller reports for a same-session
// (inline) dispatch on `flow record dispatch end` (KAN-525): the four
// figures the ledger's token line renders, under the metrics bag's own
// snake_case names. Every field is a plain int64 with no omitempty
// deliberately -- a reported zero is a reported figure, never an omitted
// one, and a bag this marshals into always carries exactly the four keys.
type TokenReport struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
}

// Finding is one review-panel finding. Ref is unique per change, not per
// round: a fix round updates the row's Status in place, so a change's
// findings never accumulate a second row for the same reference.
//
// DispatchSeq names the dispatch that raised the finding, by that
// dispatch's Seq within the same change -- the identifier a caller has,
// where the store's own row id is not. It is nil for a finding no single
// dispatch raised, which is a legitimate case rather than a missing value.
//
// Supersedes and RegressionOf are the finding's lineage (KAN-507): both
// name an earlier finding's Ref within the same change, and both are
// optional. Supersedes says this finding is the same underlying defect
// re-raised under a new ref -- the F40 -> F50 chain a fix round's re-read
// produces. RegressionOf says this finding was caused by an earlier
// finding's fix, which is what makes "findings caused by fixes" a
// countable metric rather than a note-reading exercise. The store refuses
// a link naming a ref the change does not hold, and a finding linking to
// itself -- a lineage column that can be silently wrong is worse than one
// that refuses.
//
// Category is the structured deferral category (`doc-only`, `pre-existing`,
// `cosmetic`, `coverage-gap`, `out-of-scope`, `other`) that rides beside a
// `deferred <reason>` status, kept for the historical rows and migration
// 0025 that carry it -- nothing is deferred now (KAN-862). It is empty for every other status and
// for deferrals recorded without naming one -- absence, never a guessed
// word.
//
// TaskID is the task id from the tasks.md heading whose commit the
// finding's location falls in, as Dispatch.TaskID means it -- what keeps
// panel yield attributable per task. It is empty for a finding spanning
// tasks or falling in none.
type Finding struct {
	Ref         string `json:"ref"`
	DispatchSeq *int   `json:"dispatchSeq,omitempty"`
	Round       int    `json:"round"`
	Slot        string `json:"slot"`
	Severity    string `json:"severity"`
	Location    string `json:"location,omitempty"`
	Note        string `json:"note"`
	Status      string `json:"status"`
	Reproducer  string `json:"reproducer,omitempty"`
	Supersedes  string `json:"supersedes,omitempty"`
	TaskID      string `json:"taskId,omitempty"`
}

// Decision is one run's dynamic decision: the whole `## Decision` block as
// JSON. SessionToken is unique per change -- a run's decision is recorded
// once and updated in place on replay, the same idempotency
// RecordDispatch's Key gives a dispatch row.
type Decision struct {
	ID           int64           `json:"id"`
	SessionToken string          `json:"sessionToken"`
	RecordedAt   time.Time       `json:"recordedAt"`
	Decision     json.RawMessage `json:"decision"`
}

// SelfReviewSha and IssueKey are the shapes a self-review finding's ref
// takes: the landed sha of a fixed finding and the issue key of a filed one.
// The report guard and the store both read them, so the two cannot drift.
var (
	SelfReviewSha = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	IssueKey      = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
)

// SelfReviewFinding is one /flow-self-review finding and its outcome
// (KAN-875). Disposition is the closed set fixed/filed/declined/noted/suggested; Ref is the
// landed sha for fixed, the issue key for filed and empty for declined and
// noted.
type SelfReviewFinding struct {
	ID          int64  `json:"id"`
	Change      string `json:"change"`
	Angle       string `json:"angle"`
	Note        string `json:"note"`
	Disposition string `json:"disposition"`
	Ref         string `json:"ref,omitempty"`
	// Severity is critical, important or minor, empty when none was graded.
	Severity string `json:"severity,omitempty"`
	// Detail is the finding's full markdown body: what was found, why it matters, how it
	// was fixed or how to fix it, the definition of done and its evidence.
	Detail string `json:"detail,omitempty"`
	// ReviewStatus is to-review, approved or declined on a suggested finding, empty on every other.
	ReviewStatus string    `json:"reviewStatus,omitempty"`
	RecordedAt   time.Time `json:"recordedAt"`
	// Kind is fix, cut or simplify on an enriched finding (Note is its title), empty on an older row.
	// An enriched finding carries every one of Impact through Files.
	Kind      string   `json:"kind,omitempty"`
	Impact    string   `json:"impact,omitempty"`
	Evidence  string   `json:"evidence,omitempty"`
	RootCause string   `json:"rootCause,omitempty"`
	Proposal  string   `json:"proposal,omitempty"`
	Files     []string `json:"files,omitempty"`
	// Recurrence is derived on read: how many earlier findings of the project name one of Files.
	Recurrence int `json:"recurrence,omitempty"`
}

// SplitFiles is a comma-separated path list as SelfReviewFinding.Files holds it: each entry
// trimmed, empty ones dropped.
func SplitFiles(list string) []string {
	var out []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Pass is one pass-log entry the panel's parent records as it happens --
// the roster and reduction verdicts, the diff-size figures, the re-run
// decisions, the fix pass's agents-ran/why/diff-path facts. Before
// KAN-331 these lived only in hand-written
// final-review-panel.md and died with the worktree; they
// are rows now, and the rendered panel record is the pass log.
//
// Round mirrors Finding.Round: 0 for the initial panel's entries, 1..n
// for a fix round's. Note is the line verbatim -- the parent's own words,
// carried through the renderer's line flattening like every other
// externally-authored text.
type Pass struct {
	ID    int64  `json:"id"`
	Round int    `json:"round"`
	Note  string `json:"note"`
}

// Run is one change's whole derived record: its dispatches in seq order
// and its findings in ref order.
type Run struct {
	Change     string     `json:"change"`
	Dispatches []Dispatch `json:"dispatches"`
	Findings   []Finding  `json:"findings"`
	Passes     []Pass     `json:"passes"`
}

// HasRows reports whether the run holds any row of any kind. It is the one
// home of that row set: a caller deciding whether a change exists in the
// store at all — the self-review bundle's panel presence, for one — reads
// it rather than re-enumerating the fields, so a row kind added here is
// seen by every reader.
func (r Run) HasRows() bool {
	return len(r.Dispatches)+len(r.Findings)+len(r.Passes) > 0
}

// CostReason is why d carries no cost figure: "" when its bag has a real
// "tokens" figure (a stale "unattributed" stamp beside it loses), else the
// stamped "unattributed.reason", else reasonNotMeasured. The one precedence
// the ledger's tokenLine (render.go) and the dashboard both read.
func CostReason(d Dispatch) string {
	var m dispatchMetrics
	if err := json.Unmarshal(d.Metrics, &m); err != nil {
		return reasonNotMeasured
	}
	if m.Tokens != nil {
		return ""
	}
	if m.Unattributed != nil && m.Unattributed.Reason != "" {
		return m.Unattributed.Reason
	}
	return reasonNotMeasured
}

// GuardRun is one invocation of a flow-guard guard, as the binary itself
// records it (0001_schema.sql): which guard, in which worktree, its raw
// exit code, the binary's classification of that code, and how long it
// took. It is written for every guard the binary dispatches, whether or not
// the guard records a verdict of its own, so "which guards ever fire" has an
// answer that does not depend on each guard remembering to record one.
//
// Outcome is one of GuardRunOutcomes. RecordedAt is the caller's own
// timestamp, as Verdict.RecordedAt is. Reasons is the guard_runs.reasons
// column (0001_schema.sql): the distinct reason ids the run
// recorded, in first-seen order; nil (stored NULL) on a clear run and on a
// post from a binary that predates the column.
type GuardRun struct {
	ID         int64     `json:"id"`
	Guard      string    `json:"guard"`
	Worktree   string    `json:"worktree"`
	ExitCode   int       `json:"exitCode"`
	Outcome    string    `json:"outcome"`
	DurationMS int       `json:"durationMs"`
	RecordedAt time.Time `json:"recordedAt"`
	Reasons    []string  `json:"reasons,omitempty"`
	// Headless is the run's headless model call, nil when it made none.
	Headless *HeadlessCall `json:"headless,omitempty"`
	// Change is the change the run named (guard_runs.change), "" when it
	// named none -- every guard but run-verify-list.
	Change string `json:"change,omitempty"`
}

// HeadlessCall is one headless model call a guard run made -- pair-judge's
// judge, plan-check's decider -- in guard.Headless's wire shape. CostUSD is
// nil when the answer carried none.
type HeadlessCall struct {
	Role       string   `json:"role"`
	Model      string   `json:"model"`
	Effort     string   `json:"effort"`
	CostUSD    *float64 `json:"costUsd,omitempty"`
	DurationMS int      `json:"durationMs"`
}

// GuardRunOutcomes is the closed set GuardRun.Outcome accepts -- the same
// set 0001_schema.sql's CHECK constraint enforces.
var GuardRunOutcomes = []string{"clear", "fired", "cannot-answer"}

// GuardHelpers names the flow-guard commands that are helpers, not guards.
// Their non-zero exits are recorded in guard_runs as fires, but they refuse
// nothing, so the flow-health guard-health view leaves them out at read
// time. TestGuardHelpersAreRegistryKeys pins every entry to guard.Registry.
// The set lives here because the store and flow-guard both import records,
// where importing guard into flowd would pull every guard's init into the
// daemon (decision guard-helpers-in-records).
var GuardHelpers = []string{
	"hook",
	"integrate-change",
	"kickoff-worktree",
	"older-file",
	"pair-judge",
	"plan-check",
	"prepare-workspace",
	"project-get",
	"resolve-base-branch",
	"review-decide",
	"review-diff",
	"run-verify-list",
}

// RequestBegin is the opening half of one /flow-interactive request's
// record (KAN-1061): `flow record request begin`. It is an upsert by the
// change and N -- an empty Title or BrainstormReason leaves the stored
// value, and the stored receipt is kept from the first write. ReceivedAt
// is the instant the CLI stamped; nil is stamped by the store.
type RequestBegin struct {
	N                int        `json:"n"`
	Title            string     `json:"title,omitempty"`
	BrainstormReason string     `json:"brainstormReason,omitempty"`
	ReceivedAt       *time.Time `json:"receivedAt,omitempty"`
}

// RequestEnd is the closing half of a request's record: `flow record
// request end`. Outcome is landed, answered or dropped; landed carries both
// shas -- BaseSHA..CommitSHA is the request's landed range -- and
// answered and dropped carry neither. EndedAt is stamped as
// RequestBegin.ReceivedAt is.
type RequestEnd struct {
	N         int        `json:"n"`
	Outcome   string     `json:"outcome"`
	CommitSHA string     `json:"commitSha,omitempty"`
	BaseSHA   string     `json:"baseSha,omitempty"`
	Reason    string     `json:"reason,omitempty"` // dropped only, required: why, for the operator
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// Request is one stored request as read back. State is derived on read,
// never stored: an ended request reads its Outcome, one a stage run
// carries reads `in progress`, any other `queued`.
type Request struct {
	N                int        `json:"n"`
	Title            string     `json:"title"`
	BrainstormReason string     `json:"brainstormReason"`
	ReceivedAt       time.Time  `json:"receivedAt"`
	EndedAt          *time.Time `json:"endedAt"`
	Outcome          string     `json:"outcome"`
	CommitSHA        string     `json:"commitSha"`
	BaseSHA          string     `json:"baseSha"`
	Reason           string     `json:"reason"`
	State            string     `json:"state"`
}

// Older is one older defect -- a late review's `older:` line, a defect the
// fix diff did not cause (skills/flow/verify.md) -- recorded by `flow record
// older` and filed into a Jira "Older issues" bucket at landing. Text is the
// line verbatim, `<defect> — <file:line>`; FiledIn is the bucket's issue key,
// empty until filed. A write carries Text alone.
type Older struct {
	ID        int64     `json:"id"`
	Change    string    `json:"change"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
	FiledIn   string    `json:"filedIn"`
}

// OlderFiling is POST /api/v1/jira/older's answer: how many rows it filed,
// and the bucket keys they went to, in filing order.
type OlderFiling struct {
	Filed int      `json:"filed"`
	Keys  []string `json:"keys"`
}
