// Package records holds the wire shape of a change's derived run record --
// every subagent dispatch and every review-panel finding -- shared by the
// store, the API, the client and (from this change's renderer) the Markdown
// rendering. It holds data and rendering, nothing else, and imports only
// the standard library so that every layer above can depend on it without
// dragging a database or an HTTP client with it.
package records

import (
	"bytes"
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
// DiffBase is the sha the diff this dispatch was given was computed
// from -- or a comma-joined list of shas, one per worktree, where the
// dispatch was given one delta per worktree -- the answer to "what has this slot already read". A Full panel
// re-run hands each slot only its own delta, and that delta is anchored
// at the slot's own last read rather than at the current round, because
// a Targeted round re-runs slot 0 and the slots that raised findings, so
// a slot arriving at a Full pass may have missed rounds in between.
//
// It is optional and its absence is ordinary: every implementer dispatch
// and the primary reviewer's own dispatch read the whole diff and record
// none. An absent value is "" and means "this dispatch read no delta",
// and a slot for which no base is held is given the whole diff rather
// than a delta anchored at nothing -- an unrecorded base is not a small
// delta.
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
	DiffBase   string `json:"diffBase,omitempty"`
	// RoundBase is the fix round's base sha a scoped visual-verify re-run
	// was begun with (-round-base); empty on every unscoped dispatch.
	RoundBase string `json:"roundBase,omitempty"`
	// PairPick is the pair judge's `<source>: <reason>` the dispatch was
	// begun with (-pair-pick); empty on a dispatch no judge picked (KAN-1119).
	PairPick string `json:"pairPick,omitempty"`
	// PolicyRole is the allowed-pairs role the dispatch's prompt named on
	// its `Role:` line (-policy-role); empty where none was passed.
	PolicyRole string `json:"policyRole,omitempty"`
	// Request is the /flow-interactive request an operator-asked dispatch
	// ran for (-request); nil on every other row (kan-1081 self-review, F5).
	Request      *int            `json:"request,omitempty"`
	Outcome      string          `json:"outcome,omitempty"`
	Cause        string          `json:"cause,omitempty"`
	CauseDetail  string          `json:"causeDetail,omitempty"`
	SessionToken string          `json:"sessionToken,omitempty"`
	SessionID    string          `json:"sessionId,omitempty"`
	StartedAt    time.Time       `json:"startedAt"`
	EndedAt      *time.Time      `json:"endedAt,omitempty"`
	Metrics      json.RawMessage `json:"metrics,omitempty"`
	Notes        string          `json:"notes,omitempty"`
	// Retimed is the audit flowd's dispatches/retime endpoint leaves; nil on a
	// row never retimed.
	Retimed *Retime `json:"retimed,omitempty"`
	// TimeSplit is the agent transcript's harvest.TimeSplit inside the
	// row's window, as flowd's harvest tick stored it (0115_time_splits.sql);
	// nil until stored and where no transcript was found.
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

// DispatchRetime is one flowd's dispatches/retime endpoint request: row ID's new
// instants, an optional commit (empty keeps the stored one) and the
// required reason.
type DispatchRetime struct {
	ID        int64     `json:"id"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	CommitSHA string    `json:"commitSha,omitempty"`
	Reason    string    `json:"reason"`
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
// session itself -- an inline implementer, an inline verifier -- would
// otherwise carry an empty bag and read "not measured" forever, and the
// caller, which did the work, reports it here at close. It is optional
// and nil means "not reported": the ordinary case for every subagent
// dispatch, whose figures still come from the transcript. The figures are
// the caller's own statement, never verified here -- the store stamps the
// row so a rendered ledger can say whose statement a token line is.
type DispatchEnd struct {
	SessionToken string `json:"sessionToken"`
	Key          string `json:"key"`
	CommitSHA    string `json:"commitSha,omitempty"`
	Outcome      string `json:"outcome,omitempty"`
	Cause        string `json:"cause,omitempty"`
	// CauseDetail is free text beside Cause (the red verify's log path);
	// it follows Cause's last-write-wins and is never grouped on.
	CauseDetail string       `json:"causeDetail,omitempty"`
	EndedAt     time.Time    `json:"endedAt"`
	AgentID     string       `json:"agentId,omitempty"`
	Tokens      *TokenReport `json:"tokens,omitempty"`
	// DiffBase corrects the HEAD(s) begin recorded, as Dispatch.DiffBase
	// reads; empty leaves begin's value (kan-1008's self-review: a wrong
	// visual-verify base could only be patched by a second, agentless row).
	DiffBase string `json:"diffBase,omitempty"`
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
// Pattern labels the finding an instance of a recurring defect
// (KAN-416) -- "restyled row loses its handler" -- normalized by the store
// to lowercase kebab, so a panel can query the pattern's recurrence across
// changes instead of depending on a reviewer recalling it. It is optional:
// most findings are not instances of any named pattern, and an empty value
// is that absence, never a guessed label.
//
// TaskID is the task id from the tasks.md heading whose commit the
// finding's location falls in, as Dispatch.TaskID means it -- what keeps
// panel yield attributable per task. It is empty for a finding spanning
// tasks or falling in none.
type Finding struct {
	Ref          string `json:"ref"`
	DispatchSeq  *int   `json:"dispatchSeq,omitempty"`
	Round        int    `json:"round"`
	Slot         string `json:"slot"`
	Severity     string `json:"severity"`
	Location     string `json:"location,omitempty"`
	Note         string `json:"note"`
	Status       string `json:"status"`
	Category     string `json:"category,omitempty"`
	Reproducer   string `json:"reproducer,omitempty"`
	Supersedes   string `json:"supersedes,omitempty"`
	RegressionOf string `json:"regressionOf,omitempty"`
	Pattern      string `json:"pattern,omitempty"`
	TaskID       string `json:"taskId,omitempty"`
}

// FindingPatternSummary is one row of the finding-pattern registry: the
// recurrence facts about one pattern across a whole project -- how many
// findings carry it, across how many changes, and when the first and last
// occurrences were labeled. Changes counts distinct change names, so one
// change restating a finding under a new ref counts once.
type FindingPatternSummary struct {
	Pattern     string    `json:"pattern"`
	Occurrences int       `json:"occurrences"`
	Changes     int       `json:"changes"`
	FirstSeen   time.Time `json:"firstSeen"`
	LastSeen    time.Time `json:"lastSeen"`
}

// FindingPatternOccurrence is one past finding behind a pattern: the
// finding-identity a panel reads to judge recurrence, joined from the
// labeled occurrence's own change and finding. RecordedAt is when the
// occurrence was labeled, not when the finding was raised -- the findings
// table carries no raise instant, and the labeling instant is the one fact
// the registry itself can vouch for.
type FindingPatternOccurrence struct {
	Change     string    `json:"change"`
	Ref        string    `json:"ref"`
	Severity   string    `json:"severity"`
	Status     string    `json:"status"`
	Note       string    `json:"note"`
	RecordedAt time.Time `json:"recordedAt"`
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

// ChangeSummary is one change's recorded summary: the run's own handoff
// report stating what changed and why, what was verified and how, and what
// was deliberately left out, stored verbatim as the Markdown the run wrote.
// It is the self-review context bundle's first source, so a deferred
// reasoning pass reads the change's own statement from the store.
//
// One row per change, last write wins: a fix run's summary replaces the
// earlier one, and a replayed write updates the row the run already
// recorded. Unlike Decision there is no session token -- the per-change
// unique constraint alone provides the idempotency, and the store keeps no
// per-run history of the summary.
type ChangeSummary struct {
	ID         int64     `json:"id"`
	Summary    string    `json:"summary"`
	RecordedAt time.Time `json:"recordedAt"`
}

// Verdict is one recorded outcome a guard reached against one worktree, at
// one point in time -- the record a guard leaves behind so that "this guard tripped here before" stops
// being a fact only memory or chat holds.
//
// Change is the change name on the read side (joined from `changes`, the
// way ListVerdicts and RunRecord report it) and is left empty on the write
// side, where the URL already names the change.
//
// Verdict carries the guard's whole verdict line verbatim -- e.g.
// "OUTSTANDING: <worktree> -- <breakdown>" -- rather than a structured
// breakdown of its own, so the reason the guard gave survives exactly as an
// operator saw it, without a second schema to keep in sync with the first.
//
// FlaggedAt is a pointer because a verdict starts unflagged: nil means "no
// operator has said this was a false positive", not "flagged at the zero
// time", and it is only ever set together with FalsePositiveReason.
type Verdict struct {
	ID                  int64      `json:"id"`
	Change              string     `json:"change,omitempty"`
	Guard               string     `json:"guard"`
	Worktree            string     `json:"worktree"`
	Verdict             string     `json:"verdict"`
	RecordedAt          time.Time  `json:"recordedAt"`
	FalsePositive       bool       `json:"falsePositive"`
	FalsePositiveReason string     `json:"falsePositiveReason,omitempty"`
	FlaggedAt           *time.Time `json:"flaggedAt,omitempty"`
}

// VerdictFlag is the payload a false-positive flag carries: an
// operator's judgment that the most recent verdict a named guard reached
// for a change was wrong, and why. It names no verdict id, deliberately --
// see FlagVerdictFalsePositive's own doc comment for why "the latest one
// for this change and guard" is the row it always means.
type VerdictFlag struct {
	Guard  string `json:"guard"`
	Reason string `json:"reason"`
}

// Substitution is one recorded guard hand-substitution: a guard a run's
// conductor could not run, the project topology it failed on, and the
// substitution that was used in its place (KAN-417). Verdict is the record
// a guard that RAN leaves behind; Substitution is the record for the guard
// that never got that far -- the evidence that would justify and shape a
// cross-repo fix, which before this row lived only in the handoff prose.
//
// Shape is the pipeline's own topology vocabulary for a change --
// "single-repo" or "cross-repo", the same words flow-guard gather-dispatch-context's
// eighth argument validates and Hazard.Applies composes with -- constrained
// at the store rather than free text: "three-repo" is a kind of cross-repo,
// and Substitution is where the specifics belong.
//
// Change is the change name on the read side (joined from `changes`, the
// way ListVerdicts reports it) and is left empty on the write side, where
// the URL already names the change.
//
// Every write inserts a new row, exactly as RecordVerdict does: a guard
// hand-substituted five times in one run is five rows of evidence, never
// one replayed write.
type Substitution struct {
	ID           int64     `json:"id"`
	Change       string    `json:"change,omitempty"`
	Guard        string    `json:"guard"`
	Shape        string    `json:"shape"`
	Substitution string    `json:"substitution"`
	RecordedAt   time.Time `json:"recordedAt"`
}

// VerifyRun is one verify run of a change -- a run-verify-list or a
// recapture -- with its wall-clock seconds and test counts, so a run's cost
// is visible. Every write inserts a new row.
type VerifyRun struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind"`
	Label      string    `json:"label"`
	Seconds    int       `json:"seconds"`
	Tests      int       `json:"tests"`
	Failed     int       `json:"failed"`
	ExitCode   int       `json:"exitCode"`
	Flaky      *int      `json:"flaky,omitempty"` // tests passed only on retry; nil when not recorded
	RecordedAt time.Time `json:"recordedAt"`
}

// Incident is one per-project record of a guard actually costing time: what
// guard, what went wrong, what recovery was taken and how many minutes it
// cost. Unlike Verdict, an incident is written by hand -- see this change's
// design.md decision "incident-written-by-hand" -- because most verdicts
// are unremarkable and only a fraction ever become an incident worth
// keeping.
//
// Change is optional on both sides: an incident can be recorded against a
// project with no change in flight, or after the change that produced it
// has archived, so a NULL/empty Change is a legitimate case rather than a
// missing value.
type Incident struct {
	ID          int64     `json:"id"`
	Change      string    `json:"change,omitempty"`
	Guard       string    `json:"guard"`
	Symptom     string    `json:"symptom"`
	Recovery    string    `json:"recovery"`
	MinutesLost int       `json:"minutesLost"`
	OccurredAt  time.Time `json:"occurredAt"`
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
// BlastRadius is the finding's file count, nil when none was counted.
type SelfReviewFinding struct {
	ID          int64  `json:"id"`
	Change      string `json:"change"`
	Angle       string `json:"angle"`
	Note        string `json:"note"`
	Disposition string `json:"disposition"`
	Ref         string `json:"ref,omitempty"`
	BlastRadius *int   `json:"blastRadius,omitempty"`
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

// Hazard is a proactive, per-project warning a dispatch bundle carries
// before it costs time -- incidents' proactive sibling (KAN-452). Applies
// is a closed vocabulary matching how the pipeline classifies a change:
// "all" injects into every bundle, "cross-repo"/"single-repo" only into
// bundles whose caller passed that shape. Active is the retire flag: rows
// are retired, never deleted, so the record of what warnings a project
// carried survives.
type Hazard struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Body      string    `json:"body"`
	Applies   string    `json:"applies"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"createdAt"`
}

// SuiteRun is one timed suite execution on one machine, posted to flowd's
// suite-runs endpoint (the `flow suite` CLI that posted it is removed). ExitCode is the child's own exit status, so a
// failed run's duration can be stored without ever presenting itself as a
// runtime figure: the reader's summary counts passing runs only.
type SuiteRun struct {
	ID         int64     `json:"id"`
	Suite      string    `json:"suite"`
	Host       string    `json:"host"`
	DurationMs int64     `json:"durationMs"`
	ExitCode   int       `json:"exitCode"`
	RanAt      time.Time `json:"ranAt"`
	// Tests is the run's per-test costs (KAN-1124); empty for a run
	// whose output carried no `go test -json` event, and on every row the
	// summary reads return.
	Tests []SuiteRunTest `json:"tests,omitempty"`
	// MainCheckoutPath is the recording checkout's main checkout, sent so
	// the store registers a project no change ever
	// created; empty on every read.
	MainCheckoutPath string `json:"mainCheckoutPath,omitempty"`
}

// SuiteRunTest is one top-level test's cost within a suite run: its own
// elapsed time plus that of every descendant that paused for t.Parallel.
type SuiteRunTest struct {
	Package string `json:"package"`
	Test    string `json:"test"`
	CostMs  int64  `json:"costMs"`
}

// SpecLastRun is one spec file's inventory row: when it last ran and how
// many changes the project has recorded since -- the unrun-for-N stat
// KAN-418 wants surfaced rather than discovered by accident. LastRanAt is
// nil for a spec the inventory named that has no recorded run; its
// ChangesSince is then the project's whole change count, because the spec
// has been unrun for every change there is.
type SpecLastRun struct {
	Spec         string     `json:"spec"`
	LastRanAt    *time.Time `json:"lastRanAt"`
	ChangesSince int        `json:"changesSince"`
}

// TaskCount is one observation of a change plan's total column-0 task
// count, recorded when the plan is written and again whenever a fix round
// appends to it. Planned and appended are derived from the series -- the
// first observation and the latest minus it -- never stored, so the rows
// themselves are the growth trend (KAN-415). Corrections is the plan's
// count of `Correction (YYYY-MM-DD):` paragraphs at the same observation
// (KAN-1067); a client
// that omits it records 0.
type TaskCount struct {
	ID          int64     `json:"id"`
	TotalTasks  int       `json:"totalTasks"`
	Corrections int       `json:"corrections"`
	ObservedAt  time.Time `json:"observedAt"`
}

// Pass is one pass-log entry the panel's parent records as it happens --
// the roster and reduction verdicts, the diff-size figures, the re-run
// decisions, the fix pass's agents-ran/why/diff-path facts. Before
// KAN-331 these lived only in the hand-written
// .superpowers/sdd/final-review-panel.md and died with the worktree; they
// are rows now, and the rendered panel record is the pass log.
//
// Round mirrors Finding.Round: 0 for the initial panel's entries, 1..n
// for a fix round's. Note is the line verbatim -- the parent's own words,
// carried through the renderer's marker neutralisation like every other
// externally-authored text.
type Pass struct {
	ID    int64  `json:"id"`
	Round int    `json:"round"`
	Note  string `json:"note"`
}

// Mutation is one fix-mutation: line of the fix round's mutation proof,
// transcribed by the parent from the fix subagent's report: the path that
// was mutated, what was mutated, and the test that failed -- or, on the
// contract's exemption form, mutated "none" and test carrying the reason.
// Rows are append-only and Round-scoped; the fix-mutations-total count is
// the round's own row count, rendered per round, never stored.
type Mutation struct {
	ID      int64  `json:"id"`
	Round   int    `json:"round"`
	Path    string `json:"path"`
	Mutated string `json:"mutated"`
	Test    string `json:"test"`
}

// Run is one change's whole derived record: its dispatches in seq order
// and its findings in ref order.
type Run struct {
	Change     string     `json:"change"`
	Dispatches []Dispatch `json:"dispatches"`
	Findings   []Finding  `json:"findings"`
	Passes     []Pass     `json:"passes"`
	Mutations  []Mutation `json:"mutations"`
}

// HasRows reports whether the run holds any row of any kind. It is the one
// home of that row set: a caller deciding whether a change exists in the
// store at all — the self-review bundle's panel presence, for one — reads
// it rather than re-enumerating the fields, so a row kind added here is
// seen by every reader.
func (r Run) HasRows() bool {
	return len(r.Dispatches)+len(r.Findings)+len(r.Passes)+len(r.Mutations) > 0
}

// CostStatus is the wire shape GET .../cost-status answers: how many of a
// change's dispatches carry no cost figure, and, for those that do not,
// why -- one count per raw reason a producer stamped
// (internal/harvest/watcher.go's resolveSessionTokens and
// internal/store's MarkDispatchesUnattributed; the third producer,
// MarkDispatchesUnattributedByID, was removed by KAN-414 when the
// dispatch-grain ambiguity it stamped became an apportionment, so the
// rows it stamped are historic ones). It exists so a reader of that route
// can state a change's cost honestly without deriving the figure by hand.
//
// Reasons is keyed by the reason string verbatim, the same value
// tokenLine (render.go) switches on -- never its rendered prose -- since
// this is a machine-readable count, not a line meant for the ledger.
type CostStatus struct {
	Unattributed int            `json:"unattributed"`
	Reasons      map[string]int `json:"reasons"`
}

// CostStatusOf summarises r's dispatches into a CostStatus, applying
// exactly the precedence tokenLine (render.go) applies to one dispatch at
// a time: a dispatch carrying a real "tokens" figure is measured, never
// unattributed, even where it also carries a stale "unattributed" stamp --
// MarkDispatchesUnattributed's own doc comment explains why that
// contradiction is possible and why the measurement wins. A dispatch with
// no "tokens" key and a non-empty "unattributed.reason" counts under that
// reason. And a dispatch with neither -- the empty `{}` bag, the permanent
// shape of everything no producer ever measured or stamped (a dispatch on
// a harness that writes no transcript, one whose records never reached a
// window, one recorded before its agent id was known) -- counts too, under
// the reason `not measured` -- reasonNotMeasured, the same constant
// tokenLine renders for that state, so the two wordings cannot drift
// (F3). SKIPPING that population is what made this summary lie by
// omission (KAN-401): the command's own contract is "how many of a
// change's dispatches carry NO COST FIGURE", and a bag with no tokens key
// is exactly that, stamp or no stamp. For every store-produced row the
// ledger's `not measured` rows and this count therefore agree -- and only
// for those: a zero-length or unreadable bag renders not-measured wording
// in the ledger yet counts nothing here, both states documented below.
//
// Only a bag that is not there at all -- zero-length raw, a hand-built
// Dispatch in a test, never a store row (insertDispatch defaults metrics
// to '{}') -- counts nothing, and an unreadable bag counts nothing rather
// than being guessed at.
//
// It reuses dispatchMetrics and unattributed (render.go) rather than
// re-declaring the bag's shape a second time here: the two read the same
// wire fact -- does this dispatch have a cost figure, and if not, why --
// for two different purposes, and a second declaration of it would be
// exactly the drift Single Source of Truth exists to prevent.
func CostStatusOf(r Run) CostStatus {
	reasons := map[string]int{}
	unattributedCount := 0
	for _, d := range r.Dispatches {
		if len(bytes.TrimSpace(d.Metrics)) == 0 {
			continue
		}
		var m dispatchMetrics
		if err := json.Unmarshal(d.Metrics, &m); err != nil {
			continue
		}
		reason := CostReason(d)
		if reason == "" {
			continue
		}
		reasons[reason]++
		unattributedCount++
	}
	return CostStatus{Unattributed: unattributedCount, Reasons: reasons}
}

// CostReason is why d carries no cost figure: "" when its bag has a real
// "tokens" figure (a stale "unattributed" stamp beside it loses), else the
// stamped "unattributed.reason", else reasonNotMeasured. The one precedence
// CostStatusOf, the ledger's tokenLine (render.go) and the dashboard all
// read; CostStatusOf skips an empty or unreadable bag before asking, which
// the store never holds (metrics is NOT NULL DEFAULT '{}').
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
// records it (0032_guard_runs.sql): which guard, in which worktree, its raw
// exit code, the binary's classification of that code, and how long it
// took. It is written for every guard the binary dispatches, whether or not
// the guard records a verdict of its own, so "which guards ever fire" has an
// answer that does not depend on each guard remembering to record one.
//
// Outcome is one of GuardRunOutcomes. RecordedAt is the caller's own
// timestamp, as Verdict.RecordedAt is. Reasons is the guard_runs.reasons
// column (0064_guard_run_reasons.sql): the distinct reason ids the run
// recorded, in first-seen order; nil (stored NULL) on a clear run and on a
// post from a binary that predates the column.
type GuardRun struct {
	ID         int64  `json:"id"`
	Guard      string `json:"guard"`
	Worktree   string `json:"worktree"`
	ExitCode   int    `json:"exitCode"`
	Outcome    string `json:"outcome"`
	DurationMS int    `json:"durationMs"`
	// WaitMS is the part of DurationMS the guard spent waiting rather than
	// working -- a heavy slot's acquisition (0112_guard_run_wait.sql); 0
	// from a binary that predates it.
	WaitMS int `json:"waitMs,omitempty"`
	// BootstrapMS is the time scripts/flow-guard took before the guard's
	// dispatch -- hashing, any build, the exec (0113_guard_run_bootstrap.sql);
	// nil when the bootstrap stamped nothing.
	BootstrapMS *int      `json:"bootstrapMs,omitempty"`
	RecordedAt  time.Time `json:"recordedAt"`
	Reasons     []string  `json:"reasons,omitempty"`
	// Headless is the run's headless model call, nil when it made none.
	Headless *HeadlessCall `json:"headless,omitempty"`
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
// set 0032_guard_runs.sql's CHECK constraint enforces.
var GuardRunOutcomes = []string{"clear", "fired", "cannot-answer"}

// RetiredGuards names guards that no longer exist as flow-guard commands -- removed, or run in
// process only and so recording no run: 0128_drop_retired_guard_runs.sql moved their past runs to
// archive_guard_runs, and the guard-health view leaves them out at read time, as it does a helper,
// so a run recorded after that migration stays hidden too. A name added here is also added to a new
// migration's literal list (TestMigration0128ArchivesRetiredGuardRuns).
var RetiredGuards = []string{
	"affected-specs", "await-detached", "await-rows", "build-slot-prompt", "capture-workers",
	"check-finish-preflight", "check-fix-revert", "check-unfinished-work", "refresh-main-checkout", "remove-change-worktrees", "check-gated-verdicts", "check-guard-calls", "check-loop-dispatch", "check-open-requests", "check-panel-recorded",
	"compose-mockup-frames", "diff-groups", "draft-departures", "end-dispatch-row",
	"end-stale-dispatch-rows", "live-store-copy", "measure-visual-properties", "merge-panel-findings",
	"parallel-groups", "pipeline-fix", "prune-candidates", "rebuild-full-app-suite-zip", "recapture",
	"recover-guard-incident", "resolve-visual-screenshots", "run-detached", "run-reproducer",
	"smoke-keep", "sweep-dispatch-rows", "test-cost", "unchanged", "visual-verify-pass",
	"check-frame-constants", "check-ui-task-measured", "check-verify-env", "design-repo", "load-sets",
	"plan-triage",
}

// GuardHelpers names the flow-guard commands that are helpers, not guards.
// Their non-zero exits are recorded in guard_runs as fires, but they refuse
// nothing, so the flow-health guard-health view leaves them out at read
// time. TestGuardHelpersAreRegistryKeys pins every entry to guard.Registry.
// The set lives here because the store and flow-guard both import records,
// where importing guard into flowd would pull every guard's init into the
// daemon (decision guard-helpers-in-records).
var GuardHelpers = []string{
	"close-task",
	"hook",
	"integrate-change",
	"kickoff-worktree",
	"pair-judge",
	"plan-check",
	"prepare-workspace",
	"project-get",
	"resolve-base-branch",
	"run-verify-list",
	"stop-worktree-processes",
	"sync-onto-base",
	"throwaway-worktree",
	"visual-capture",
	"workspace",
	"write-panel-diff",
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

// SimilarSelfReviewFinding is a self-review finding returned by the similarity read, with its
// theme (read from the note's prefix) and its BM25 score against the query.
type SimilarSelfReviewFinding struct {
	SelfReviewFinding
	Theme string  `json:"theme,omitempty"`
	Score float64 `json:"score"`
}

// ConfidenceEstimate is one confidence estimate below 100% (KAN-1130): how
// confident an agent was, 1-99, that the plan is executed as written, and
// what would move it to 100. Stage is plan or implement. A plan row carries
// Disposition (raised or later) and no Task; an implement row carries Task --
// the dispatch's task ids -- and no Disposition. Gaps is the gap list
// verbatim; Tags are free-form kebab-case labels. Project is set on reads
// that span projects. ReviewStatus is the operator's review on the dashboard:
// to-review from the insert on, then approved or declined, with an optional
// Reason; neither is ever set by the caller that records the estimate.
type ConfidenceEstimate struct {
	ID          int64     `json:"id"`
	Project     string    `json:"project,omitempty"`
	Change      string    `json:"change"`
	Stage       string    `json:"stage"`
	Task        string    `json:"task,omitempty"`
	Score       int       `json:"score"`
	Gaps        []string  `json:"gaps"`
	Tags        []string  `json:"tags"`
	Disposition string    `json:"disposition,omitempty"`
	RecordedAt  time.Time `json:"recordedAt"`
	// ReviewStatus and Reason are the dashboard's review of the estimate.
	ReviewStatus string `json:"reviewStatus,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// ConfidenceTag is one tag in use on the recorded confidence estimates and
// how many rows carry it.
type ConfidenceTag struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}
