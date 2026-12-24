// Package records holds the wire shape of a change's derived run record, shared by
// the store, the API, the client and the Markdown rendering. It imports only the
// standard library, so every layer can depend on it without a database or HTTP client.
package records

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Dispatch is one recorded subagent dispatch. ID, the store's row id, keys
// MergeDispatchMetrics; Seq, store-allocated per change, is what findings refer to.
// Key, unique within its SessionToken run, makes recording idempotent; empty cannot be ended.
// AgentID tells apart overlapping dispatches ("" matches none). Model and Effort are recorded
// intent, Metrics harvester-derived; SessionID binds a row no stage run's SessionToken does.
type Dispatch struct {
	ID         int64  `json:"id"`
	AgentID    string `json:"agentId,omitempty"`
	Seq        int    `json:"seq"`
	Key        string `json:"key,omitempty"`
	StageRunID *int64 `json:"stageRunId,omitempty"`
	TaskID     string `json:"taskId,omitempty"`
	Role       string `json:"role"`
	Slot       string `json:"slot,omitempty"`
	// Kind, Round and Part are what Key says (ParseKey), set when the row is
	// begun. Round is nil where the kind has none; Part tells apart parallel
	// workers of one round. Kind is "other" on old rows no kind covers.
	Kind  string `json:"kind,omitempty"`
	Round *int   `json:"round,omitempty"`
	Part  string `json:"part,omitempty"`
	// Attempt counts the rows of one key, session token and request, from 1:
	// a begin after the latest one ended is the next. The store sets it.
	Attempt   int    `json:"attempt,omitempty"`
	Model     string `json:"model"`
	Effort    string `json:"effort,omitempty"`
	CommitSHA string `json:"commitSha,omitempty"`
	// Request is the /flow-interactive request an operator-asked dispatch
	// ran for (-request); nil on every other row.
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
}

// Retime is a retimed dispatch row's audit:
// Reason and At are the latest retime's; StartedAt and EndedAt the instants
// the first retime replaced, kept across later retimes.
type Retime struct {
	Reason    string     `json:"reason"`
	At        time.Time  `json:"at"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
}

// DispatchEnd closes a dispatch: the row is begun while it runs so harvested usage
// has a window, and is named by SessionToken and Key since a lost begin response
// returns no seq. A zero EndedAt is stamped on close; an open window claims later usage.
// A non-empty AgentID overwrites begin's; an empty one leaves it. Cause (`environment`,
// `test-failure`, `missing-fixture`) goes with `blocked`; an end without one clears it.
type DispatchEnd struct {
	SessionToken string `json:"sessionToken"`
	Key          string `json:"key"`
	// Request names which /flow-interactive request's row under Key ends,
	// as Dispatch.Request. Nil matches any request. Among the attempts, the
	// one whose agent is AgentID ends, else the latest.
	Request   *int      `json:"request,omitempty"`
	CommitSHA string    `json:"commitSha,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Cause     string    `json:"cause,omitempty"`
	EndedAt   time.Time `json:"endedAt"`
	AgentID   string    `json:"agentId,omitempty"`
	// ReEnd lets EndDispatch overwrite a closed row's ended_at. Only
	// api.ApplyDispatchEndAt sets it, on its transcript restamp; no HTTP
	// body can.
	ReEnd bool `json:"-"`
}

// Finding is one review-panel finding. Ref is unique per change, so a fix
// updates Status in place. DispatchSeq is the raising dispatch's Seq, nil when none.
// Category is a deferral category on historical `deferred <reason>` rows, else empty.
// TaskID is the tasks.md task whose commit holds the location, empty when the
// finding spans tasks or falls in none.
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

// SelfReviewFinding is one self-review finding and its outcome.
// Disposition is the closed set fixed/filed/declined/noted/suggested; Ref is the
// landed sha for fixed, the issue key for filed and empty for declined and
// noted. A noted row is read only: the store refuses to record one.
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

// Pass is one pass-log entry the panel's parent records as it happens. Round is as
// Finding.Round: 0 for the initial panel, 1..n after fixes. Note is the parent's
// line verbatim.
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

// GuardRun is one invocation of a flow-guard guard, recorded by the binary for every
// guard it dispatches. Outcome is one of GuardRunOutcomes. RecordedAt is the
// caller's timestamp. Reasons are the distinct reason ids in first-seen order, nil
// on a clear run and on posts from older binaries.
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
	// named none -- every guard but run-verify-list and run-visual.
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

// GuardHelpers names the flow-guard commands that are helpers, not guards: their
// non-zero exits refuse nothing, so guard-health leaves them out at read time.
// TestGuardHelpersAreRegistryKeys pins each to guard.Registry. It lives here because
// importing guard into flowd would pull every guard's init into the daemon.
var GuardHelpers = []string{
	"hook",
	"integrate-change",
	"kickoff-worktree",
	"pair-judge",
	"plan-check",
	"prepare-workspace",
	"project-get",
	"resolve-base-branch",
	"review-decide",
	"review-diff",
	"run-verify-list",
	"run-visual",
}

// RequestBegin is the opening half of one /flow-interactive request's
// record: `flow record request begin`. It is an upsert by the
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
// request end`. Outcome is landed, handed-off, answered or dropped; landed and
// handed-off carry both shas -- BaseSHA..CommitSHA is the request's landed or
// pushed range -- and answered and dropped carry neither. EndedAt is stamped
// as RequestBegin.ReceivedAt is.
type RequestEnd struct {
	N         int        `json:"n"`
	Outcome   string     `json:"outcome"`
	CommitSHA string     `json:"commitSha,omitempty"`
	BaseSHA   string     `json:"baseSha,omitempty"`
	PRURL     string     `json:"prUrl,omitempty"`  // handed-off only, optional: ValidPRURL
	Reason    string     `json:"reason,omitempty"` // dropped only, required: why, for the operator
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// ValidPRURL reports whether s is an absolute http or https URL.
func ValidPRURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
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
	PRURL            string     `json:"prUrl"`
	Reason           string     `json:"reason"`
	State            string     `json:"state"`
}
