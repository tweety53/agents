package harvest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// DefaultTranscriptsRootEnv, when set, overrides DefaultTranscriptsRoot --
// a test's own isolated root, the same pattern
// internal/config.StateRoot's FLOW_STATE_DIR already uses for the
// state directory.
const DefaultTranscriptsRootEnv = "FLOW_TRANSCRIPTS_DIR"

// DefaultTranscriptsRoot returns the directory Claude Code writes session
// transcripts under: DefaultTranscriptsRootEnv when set, otherwise
// "~/.claude/projects" resolved against the current user's home
// directory.
func DefaultTranscriptsRoot() (string, error) {
	if v := os.Getenv(DefaultTranscriptsRootEnv); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("harvest: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".claude", "projects"), nil
}

// HarvestSink is where a batch's results -- attributed token deltas and
// the transcript's newly consumed byte offset -- are committed together.
//
// Defined here, at the consumer, per go-interface-design: internal/harvest
// never imports internal/store, so this package -- and
// TestHarvestNeedsNoDatabase in particular -- is testable with nothing
// but a fake satisfying these two methods, no PostgreSQL required. The
// daemon wires a real implementation backed directly by *store.Store,
// whose GetHarvestOffset and CommitHarvestBatch methods are written to
// match this interface exactly (structural typing, no adapter needed --
// cmd/flowd/main.go asserts this at compile time).
//
// This interface, and the offset it makes this package's sole authority
// for, replaces an earlier design (this package's own git history) in
// which Watcher kept a local harvest-offsets.json file and committed
// metrics and the offset as two separate calls. Task 9's post-commit
// review found that design unsafe under both possible orderings of those
// two calls -- offset-then-metrics silently under-counted a batch on
// every store outage, which is the routine condition this whole change
// exists to survive, not a rare crash window; metrics-then-offset risked
// the opposite, a retried batch adding its usage twice. CommitHarvestBatch
// removes the choice by making both effects one atomic write, which is
// also what makes a purely local, uncommitted offset file redundant: the
// only offset that matters is the one Postgres holds beside the totals it
// governs.
//
// CommitHarvestBatch's expectedOffset/expectedFound parameters exist for
// a second reason, found in the same review's follow-up (F7): reading
// the offset and committing the batch are still two separate calls, so
// nothing prevents two Watchers -- two flowd processes, one stale
// alongside a freshly started one -- from both reading the same offset,
// computing overlapping deltas, and both attempting to commit. Passing
// back exactly what GetHarvestOffset returned lets the store guard the
// commit with optimistic concurrency instead: only the caller whose
// expected state still matches actually commits.
type HarvestSink interface {
	// GetHarvestOffset returns the last committed byte offset for
	// transcriptPath, and whether any batch has ever been committed for
	// it (false, with offset 0, for a transcript never seen before).
	GetHarvestOffset(ctx context.Context, transcriptPath string) (offset int64, found bool, err error)
	// CommitHarvestBatch atomically adds deltas (additive token patches,
	// keyed by stage run id; may be empty) onto whatever is already
	// stored, and advances transcriptPath's committed offset from
	// (expectedOffset, expectedFound) -- exactly what a prior
	// GetHarvestOffset call returned -- to newOffset. Either both effects
	// land or neither does.
	//
	// applied reports whether the batch was actually committed. A false
	// return with a nil error means the offset had already moved by the
	// time this call reached the store -- a concurrent committer won the
	// race for the same transcriptPath -- which is not a failure: the
	// caller should simply re-read (GetHarvestOffset) and try again on
	// its next cycle. A non-nil error is a genuine failure.
	CommitHarvestBatch(ctx context.Context, transcriptPath string, expectedOffset int64, expectedFound bool, newOffset int64, deltas map[int64]json.RawMessage) (applied bool, err error)
}

// DispatchMetricsSink is where the second attribution pass's per-dispatch
// deltas are merged -- one call per dispatch a batch touched, keyed by the
// dispatch row's own id (DispatchAttributor.Attribute returns exactly that
// key).
//
// The patch is additive: the harvester sends a batch's *delta*, never a
// cumulative total, so an implementation must add numeric leaves onto
// whatever it already holds rather than replacing them, exactly as
// CommitHarvestBatch's stage-run patches do. store.Store.MergeDispatchMetrics
// (whose signature already matches this interface exactly, no adapter
// needed) merges through jsonb_deep_add for that reason.
//
// Defined here, at the consumer, per go-interface-design, like every other
// interface in this file: internal/harvest never imports internal/store.
type DispatchMetricsSink interface {
	MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error
}

// Pricer prices one stage run's already-committed metrics -- called only
// after a harvest batch's CommitHarvestBatch call has reported the batch
// actually applied (RunOnce, below), never from inside that commit's own
// transaction: the commit's atomicity is what makes harvesting
// exactly-once, and pricing is a pure, idempotent recomputation from
// metrics already durably stored, so it has nothing to contribute to that
// atomicity and everything to lose by extending it (a slow or failing
// pricing pass would then block the harvest it has no business blocking).
//
// Defined here, at the consumer, per go-interface-design, like
// WindowSource and HarvestSink above: internal/harvest never imports
// internal/store, so *store.Store.Price (whose signature already matches
// this interface exactly, no adapter needed) is wired in only by the
// daemon, as part of the *store.Store it passes as NewWatcher's deps
// (cmd/flowd/main.go).
type Pricer interface {
	Price(ctx context.Context, stageRunID int64) error
}

// maxDispatchMetaBackfillCycles bounds how many RunOnce cycles
// maybeBackfillDispatchMeta keeps re-reading one path's sidecar before
// giving up on it: a permanently missing or corrupt sidecar must not make
// this re-read the same path forever. At cmd/flowd's harvestInterval (5s)
// 60 cycles is 5 minutes.
const maxDispatchMetaBackfillCycles = 60

// The per-row give-up reasons (decision unattributed-reason-in-metrics):
// each names the bound that dropped the row's figures for good, stamped by
// MarkDispatchUnattributed. internal/records renders them verbatim.
const (
	reasonSettleDropped      = "settle candidates overflowed"
	reasonDispatchMetaGaveUp = "dispatch-meta sidecar never arrived"
)

// Source is one transcript source: a root to walk for *.jsonl files and the
// read and parse functions for those files' own line shape. Every source
// shares the offset, attribution and commit machinery but not its line
// shape, so the parser rides with the root instead of being hardcoded in
// the read path -- another harness with a machine-readable transcript is
// one new constructor, not a fork of this file.
type Source struct {
	Root string
	// Match optionally filters discovered *.jsonl paths; nil matches every *.jsonl.
	Match func(path string) bool
	// ReadNew reads path from offset to EOF, exactly ReadNewRecords'
	// contract (transcript.go): records and commands from the complete
	// portion only, the new offset covering no partial trailing line.
	ReadNew func(path string, offset int64, openAgentCalls map[string]bool) (Batch, error)
	// Antigravity marks an Antigravity brain root, whose agents' open rows
	// RunOnce sweeps for ends (Watcher.sweepAntigravityEnds).
	Antigravity bool
}

// NewClaudeSource builds the source over a Claude Code transcripts root
// (~/.claude/projects, or FLOW_TRANSCRIPTS_DIR's override).
func NewClaudeSource(root string) Source {
	return Source{Root: root, ReadNew: ReadNewRecords}
}

// Watcher periodically scans its sources' roots for *.jsonl files and
// harvests whatever bytes are new since each one's last committed offset,
// attributing them via its Attributor and committing the result -- both
// the token deltas and the advanced offset -- through its HarvestSink in
// one atomic call per file. It never talks to PostgreSQL directly --
// only through WindowSource (via Attributor), HarvestSink, and deps (its
// Pricer, DispatchMetricsSink and DispatchWindowSource).
type Watcher struct {
	sources    []Source
	sink       HarvestSink
	attributor *Attributor
	logger     *slog.Logger

	// deps is every dependency beyond root, sink and attributor -- pricing,
	// dispatch-metrics merging and dispatch-window lookup -- as one required
	// parameter. NewWatcher panics if it is nil, so every method below can
	// call it unconditionally: harvest.NoDeps is the explicit no-op.
	deps Deps

	// dispatchAttributor is the second, dispatch-grain attribution pass
	// (design.md, "Cost attribution"), built inside NewWatcher from deps
	// (which satisfies DispatchWindowSource) rather than supplied by a
	// caller -- there is then nothing for a caller to omit, unlike the
	// WithDispatchAttribution option this replaced.
	dispatchAttributor *DispatchAttributor

	// seenOffsets remembers, per transcript path, the committed offset this
	// Watcher last read up to or committed (design.md,
	// skip-unchanged-by-size). RunOnce skips the offset lookup and the read
	// for a path whose current size equals it: the ordinary path already
	// treats offset == size as "nothing new", so the skip changes no
	// outcome, only the store query and file open an idle cycle paid per
	// transcript. Any other size -- growth, truncation, a path not yet
	// seen -- takes the ordinary path. Not persisted and not mutex-guarded,
	// for the same reasons tokenCycles is not.
	seenOffsets map[string]int64

	// lastMessageID is, per path, the last usage record a committed batch
	// carried -- its message.id and the output and thinking counts already
	// counted for it. One API response is written as several lines seconds
	// apart, so a read often ends mid-message; the next read's leading
	// lines repeat that message's usage and are dropped here, or every
	// straddling message counts twice -- save the output a later line adds
	// over the count already counted, which is kept as its own record. Not
	// persisted, for the same reasons seenOffsets is not.
	lastMessageID map[string]carriedMessage

	// pendingDispatchMeta remembers, per subagent transcript path whose
	// most recently committed batch carried dispatch tokens but no
	// descriptors (ReadDispatchMeta found no sidecar at commit time), the
	// stage-run-id -> agentId pairs that batch attributed tokens to (F4,
	// pass 1 of this change's own review panel). A sidecar written after
	// its transcript has already been fully harvested -- the meta file is
	// flushed on a slightly different schedule than the transcript line
	// it describes, so this is not a rare race -- would otherwise never
	// get another chance: newOffset == offset on every later cycle for
	// that path (nothing new to read), which skipped ReadDispatchMeta
	// entirely before this map existed, permanently committing
	// hasMeta=false. maybeBackfillDispatchMeta (below) is what spends
	// this map: on exactly that "nothing new" branch, it re-reads the
	// sidecar and, once found, commits a descriptors-only patch (zero
	// TokenDelta, so nothing sums twice) to the remembered stage run ids,
	// never re-attributing the transcript's own already-committed tokens.
	//
	// Like tokenCycles and gaveUpTokens above, this is purely local,
	// in-memory bookkeeping, not persisted: a daemon restart loses
	// pending entries, which only means a sidecar that arrived late
	// during the previous process's lifetime and had not yet been
	// backfilled goes unbackfilled after a restart -- not a correctness hazard, since
	// the tokens themselves were already committed durably either way,
	// only the descriptors would stay absent. Not guarded by a mutex, for
	// the same reason those two maps are not: RunOnce is never called
	// concurrently with itself on one Watcher.
	pendingDispatchMeta map[string]map[int64]string

	// dispatchMetaCycles and gaveUpDispatchMeta bound maybeBackfillDispatchMeta
	// the same way tokenCycles and gaveUpTokens above bound the session-token
	// retry path (F31, pass 7 of this change's own review panel): before
	// these existed, a permanently missing or corrupt sidecar made
	// maybeBackfillDispatchMeta re-read the same path on every idle cycle
	// for this process's whole lifetime. dispatchMetaCycles counts, per
	// path, how many cycles have found still no sidecar; once it reaches
	// maxDispatchMetaBackfillCycles, gaveUpDispatchMeta[path] is set,
	// pendingDispatchMeta[path] is dropped, and RunOnce's own "else"
	// branch above stops re-adding entries for that path -- a give-up
	// that actually stops looking, not merely stops logging, exactly like
	// gaveUpTokens. Neither map is persisted or mutex-guarded, for the
	// same reasons tokenCycles and gaveUpTokens are not.
	dispatchMetaCycles map[string]int
	gaveUpDispatchMeta map[string]bool

	// openAgentCalls carries, per transcript path, the agent tool_use ids
	// no tool_result has resolved yet -- the set the next read joins
	// denials against, so a dispatch whose launch never came can still be
	// recognised as denied when its error result lands in a later batch.
	// A path whose set outgrows the cap is cleared wholesale rather than
	// grown without end, losing only the ability to join a straddled denial.
	openAgentCalls map[string]map[string]bool

	// settleCandidates and launchInstants carry, per transcript path, the
	// begun rows the settle pass has not settled yet and every launch and
	// denial instant seen (Watcher.settleClosedRows). Bounded, oldest
	// dropped; a dropped candidate stays unsettled, the ordinary silence.
	settleCandidates map[string][]dispatchBeginEvent
	launchInstants   map[string][]time.Time
	// agSwept is each open Antigravity agent's transcript size at its last
	// sweep (sweepAntigravityEnds), so an unchanged file is not re-read.
	agSwept map[string]int64
	// agSweepFailed holds the agents whose sweep end failed and was warned.
	agSweepFailed map[string]bool
	// agSweepCursor is the last agent id the previous sweep page reached;
	// empty starts from the first.
	agSweepCursor string

	// agInvokes and agCreated are, per Antigravity parent path, the
	// invoke_subagent keys no launch has taken yet and the created
	// subagents not yet paired with one (resolveAntigravityLaunches).
	agInvokes map[string][]agInvoke
	agCreated map[string][]agCreated
	// now is the clock agLaunchWait is measured on.
	now func() time.Time
}

// agCreated is a created Antigravity subagent awaiting its key. read is
// whether its transcript's first line was read and named no key.
type agCreated struct {
	convID string
	seen   time.Time
	read   bool
}

// agLaunchWait is how long a created subagent waits for its own transcript
// to name its key before it takes the oldest unclaimed invoke's key.
const agLaunchWait = 2 * time.Minute

// agInvokesMax bounds a path's unclaimed invokes: an invoke that never
// created a subagent would otherwise stay forever.
const agInvokesMax = 256

// NewWatcher builds a Watcher over sources (each root scanned recursively
// for *.jsonl files, each file parsed by its own source's read functions),
// sink (where offsets are read from and results are committed to) and
// attributor (how records become deltas). deps is
// every other dependency -- required, not optional: NewWatcher
// panics if it is nil rather than silently building a Watcher that prices
// nothing and charges no dispatch. A caller with nothing to wire
// passes harvest.NoDeps{} to opt out explicitly. logger may be nil.
func NewWatcher(sources []Source, sink HarvestSink, attributor *Attributor, deps Deps, logger *slog.Logger) *Watcher {
	if deps == nil {
		panic("harvest.NewWatcher: deps is nil; pass harvest.NoDeps{} to opt out explicitly")
	}
	return &Watcher{
		sources:             sources,
		sink:                sink,
		attributor:          attributor,
		deps:                deps,
		dispatchAttributor:  NewDispatchAttributor(deps),
		logger:              logger,
		seenOffsets:         make(map[string]int64),
		lastMessageID:       make(map[string]carriedMessage),
		pendingDispatchMeta: make(map[string]map[int64]string),
		dispatchMetaCycles:  make(map[string]int),
		gaveUpDispatchMeta:  make(map[string]bool),
		openAgentCalls:      make(map[string]map[string]bool),
		settleCandidates:    make(map[string][]dispatchBeginEvent),
		launchInstants:      make(map[string][]time.Time),
		agSwept:             make(map[string]int64),
		agSweepFailed:       make(map[string]bool),
		agInvokes:           make(map[string][]agInvoke),
		agCreated:           make(map[string][]agCreated),
		now:                 time.Now,
	}
}

// RunOnce performs a single scan-and-harvest pass: every *.jsonl file
// under the watcher's root is read from its last committed offset
// (HarvestSink.GetHarvestOffset), attributed, and committed -- offset and
// deltas together, atomically -- through HarvestSink.CommitHarvestBatch.
//
// A failure at any point for one file (reading the transcript, looking
// up its committed offset, attributing its records, or committing the
// result) is logged and this loop moves on to the next file, rather than
// aborting the whole pass -- one bad file must never starve every other
// session's harvesting. Because nothing about a file's committed state
// changes until CommitHarvestBatch succeeds, a failure anywhere before
// that call leaves the file exactly as it was: the next RunOnce reads
// the same bytes from the same offset and tries again, with no risk of
// either losing that batch's usage or adding it twice.
//
// A commit that reports applied=false with a nil error (HarvestSink's own
// doc comment) is not logged as a failure at all: it means a concurrent
// harvester already advanced this file's offset first, which is the
// ordinary, correct outcome of losing that race, not an error condition
// -- the next RunOnce simply re-reads the current state and tries again.
//
// RunOnce returns the number of files whose newly read records were
// successfully committed by this call.
func (w *Watcher) RunOnce(ctx context.Context) (int, error) {
	type transcriptSet struct {
		source Source
		files  []string
	}
	var sets []transcriptSet
	for _, source := range w.sources {
		files, err := discoverTranscripts(source.Root, source.Match)
		if err != nil {
			return 0, err
		}
		sets = append(sets, transcriptSet{source: source, files: files})
	}

	touchedFiles := 0
	for _, set := range sets {
		for _, path := range set.files {
			if ctx.Err() != nil {
				return touchedFiles, ctx.Err()
			}

			// skip-unchanged-by-size (design.md): a size equal to the offset
			// this Watcher last saw committed means nothing new to read, the
			// same verdict the newOffset == offset branch below reaches -- so
			// only the late-sidecar backfill that branch runs is kept.
			if info, err := os.Stat(path); err == nil {
				if seen, ok := w.seenOffsets[path]; ok && seen == info.Size() {
					w.maybeBackfillDispatchMeta(ctx, path)
					w.resolveAntigravityLaunches(ctx, path)
					continue
				}
			}

			offset, found, err := w.sink.GetHarvestOffset(ctx, path)
			if err != nil {
				w.warn("harvest: get committed offset failed, will retry", "path", path, "error", err)
				continue
			}

			batch, err := set.source.ReadNew(path, offset, w.openAgentCalls[path])
			if err != nil {
				w.warn("harvest: read transcript failed, will retry", "path", path, "error", err)
				continue
			}
			records, commands, launches, denials, newOffset :=
				batch.Records, batch.Commands, batch.Launches, batch.Denials, batch.NewOffset
			read := records
			records = dropCarriedMessage(records, w.lastMessageID[path])

			if newOffset == offset {
				// Nothing new (or only a partial trailing line) since last
				// time -- but a sidecar this path's earlier batch could not
				// find may have landed since then (F4), so give it one
				// chance before moving on rather than skipping this path
				// outright.
				w.seenOffsets[path] = offset
				w.maybeBackfillDispatchMeta(ctx, path)
				w.resolveAntigravityLaunches(ctx, path)
				continue
			}

			deltas, err := w.attributor.Attribute(ctx, records)
			if err != nil {
				w.warn("harvest: attribute failed, will retry", "path", path, "error", err)
				continue
			}

			// ReadDispatchMeta reads path's own sidecar, once per file, right
			// here -- this loop already holds path, which Attribute never
			// sees (it works from records alone). A subagent transcript's
			// every record shares this same file's own agentId, so the single meta value
			// read here applies to every dispatch entry any of this batch's
			// deltas carry. hasMeta is false, and meta is the zero value, for
			// a main-session transcript or a subagent transcript with no
			// sidecar -- encodePatches then omits the descriptors entirely
			// rather than inventing them (DispatchBucket's own doc comment,
			// attribute.go).
			meta, hasMeta := ReadDispatchMeta(path)

			patches, err := encodePatches(deltas, meta, hasMeta)
			if err != nil {
				w.warn("harvest: encode failed, will retry", "path", path, "error", err)
				continue
			}

			applied, err := w.sink.CommitHarvestBatch(ctx, path, offset, found, newOffset, patches)
			if err != nil {
				w.warn("harvest: commit failed, will retry", "path", path, "error", err)
				continue
			}
			if !applied {
				// Lost a race with a concurrent harvester for this file --
				// benign, not a warning; the next cycle re-reads and retries.
				continue
			}
			touchedFiles++
			w.seenOffsets[path] = newOffset
			w.lastMessageID[path] = lastCarriedMessage(read, w.lastMessageID[path])

			// The second, dispatch-grain attribution pass over the very same
			// records, in the same batch -- deliberately here, after
			// CommitHarvestBatch has reported the batch applied, never before
			// it. A batch withheld, refused or lost to a concurrent harvester
			// is one this cycle will read again from the same offset, and
			// merging its dispatch deltas now would add them a second time
			// when it does.
			w.attributeDispatches(ctx, records, path)

			// The launch tool results this batch just committed name the agent
			// ids the dispatch protocol no longer asks a dispatcher to type.
			// Only reached here, after the batch applied: a batch lost to a
			// concurrent harvester is re-read from the same offset next cycle,
			// so its launches are processed exactly once.
			w.stampLaunches(ctx, path, launches)
			w.noteAntigravityLaunches(path, batch.AgInvokes, batch.AgCreated)
			w.resolveAntigravityLaunches(ctx, path)
			w.syncAntigravityAgent(ctx, path, batch.AgentEnd, batch.AgentActive)
			w.settleClosedRows(ctx, path, records, commands, launches, denials, newOffset)
			w.rememberOpenAgentCalls(path, batch.OpenCalls)

			// Once this batch has actually committed, decide whether this
			// path needs a future backfill visit (F4): hasMeta true means
			// descriptors just landed for real, real content, so any
			// earlier pending entry is now stale and cleared; hasMeta false
			// means every dispatch this batch touched still has no
			// descriptors, so each is (re-)recorded for
			// maybeBackfillDispatchMeta to revisit once nothing new remains
			// to read from this path.
			if hasMeta {
				// Clear only the pending entries this batch actually delivered
				// descriptors for (F29, pass 7 of this change's own review
				// panel), never the whole per-path map. deltas can legitimately
				// be empty here -- a batch can have newOffset != offset while
				// parsing zero assistant records (interleaved tool_use/
				// tool_result lines do this routinely), and CommitHarvestBatch
				// still applies such a batch (its own doc comment says deltas
				// "may be empty"). Before this fix, an entry a strictly earlier
				// batch left pending for this same path -- while hasMeta was
				// false -- was wiped by any later batch that happened to find
				// hasMeta true, even one that delivered no descriptors at all
				// for that stageRunID, and maybeBackfillDispatchMeta never
				// revisits an entry it no longer holds: those descriptors were
				// lost permanently. A stageRunID only clears here when this
				// batch's own deltas actually carried dispatch entries for it,
				// which is exactly when encodePatches (above) just attached
				// this batch's meta to every one of them.
				if pending, ok := w.pendingDispatchMeta[path]; ok {
					for stageRunID, delta := range deltas {
						if len(delta.Dispatches) == 0 {
							continue
						}
						delete(pending, stageRunID)
					}
					if len(pending) == 0 {
						delete(w.pendingDispatchMeta, path)
					}
				}
			} else if IsAgentTranscriptPath(path) && !w.gaveUpDispatchMeta[path] {
				// Never re-add an entry for a path this Watcher has already
				// given up backfilling (F31, pass 7 of this change's own review
				// panel) -- mirrors pendingSessionTokens' own gaveUpTokens filter above: a give-up must actually stop this
				// Watcher from looking, not just stop it from logging.
				// Gated on IsAgentTranscriptPath because ReadDispatchMeta
				// looks for its sidecar only beside a subagents/ directory:
				// any other path can never grow one, so
				// remembering it here would buy maxDispatchMetaBackfillCycles
				// of futile re-reads and a give-up warning per dispatch for
				// descriptors no retry could ever produce.
				for stageRunID, delta := range deltas {
					for agentID := range delta.Dispatches {
						if w.pendingDispatchMeta[path] == nil {
							w.pendingDispatchMeta[path] = make(map[int64]string)
						}
						w.pendingDispatchMeta[path][stageRunID] = agentID
					}
				}
			}

			// Price every stage run this batch touched -- deliberately after
			// CommitHarvestBatch has already reported applied, never inside
			// it (Pricer's own doc comment explains why). A pricing failure
			// (no rate for a model, no chargeable tokens yet, or a transient
			// store error) is logged and skipped, never fatal to this pass
			// and never a reason to retry the batch itself: the metrics are
			// already durably committed either way, and the next harvest
			// cycle -- or a future re-price -- gets another chance.
			for stageRunID := range deltas {
				if err := w.deps.Price(ctx, stageRunID); err != nil {
					w.warn("harvest: price stage run failed, will retry next cycle", "stage_run_id", stageRunID, "error", err)
				}
			}
		}
	}

	for _, source := range w.sources {
		if source.Antigravity {
			w.sweepAntigravityEnds(ctx, source.Root)
		}
	}
	return touchedFiles, nil
}

// attributeDispatches runs the second attribution pass over one batch's
// records and merges each touched dispatch's delta into deps. Every
// Watcher runs this pass unconditionally: dispatchAttributor is
// built inside NewWatcher from deps, which also carries the sink this
// merges into, so there is no longer a configured/unconfigured state to
// branch on the way WithDispatchAttribution's absence used to skip this
// entirely.
//
// A batch read from a per-agent transcript (path under a subagents/
// directory, IsAgentTranscriptPath) never reaches the inference pass at
// all: that file IS one agent's usage, so attributeAgentFile credits the
// dispatch rows the file's own agentId resolves to, directly
// (attributeAgentFileRecords). Routing by source matters because the
// inference pass stamped every resumed agent's rows unattributed: its
// identity pass matches several rows carrying the same agentId and its
// interval pass refuses to guess between them.
// Only batches from top-level session transcripts -- embedded sidechains,
// the shape pre-agent-file Claude transcripts
// produce -- still go through DispatchAttributor.
//
// Every failure is logged and stepped over, never returned: the first
// pass has already committed this batch atomically by the time this runs,
// and there is nothing left for a failure here to protect. Its cost is
// real and worth stating plainly -- a merge that fails loses that batch's
// dispatch figures for good, because the offset has already moved past
// the records they were computed from. That asymmetry is accepted rather
// than overlooked: stage-run attribution is the figure every existing
// aggregation reads, and making its commit wait on a second write would
// put the established grain at the mercy of the new one. A dispatch's
// bag is refilled by the next batch inside the same window in the
// ordinary case, and a dispatch that ends before one arrives is left
// understated rather than wrong -- a whole stage run's usage would be
// neither.
//
// Where a record's agent id or timestamp matched more than one dispatch --
// the ambiguity this pass once wrote off by stamping every candidate
// unattributed -- Attribute now apportions its usage across the candidates
// pro-rata by duration, and the apportioned
// shares merge through MergeDispatchMetrics beside the outright ones, each
// touched candidate's patch carrying the concurrency-attribution record
// (MetricsPatch.Apportioned) that says part of its figure was shared. The
// "do not stamp a dispatch that attributed" rule (task 6, tasks.md) has no
// work left to do: nothing is stamped, so nothing attributed can be
// contradicted by a stamp.
func (w *Watcher) attributeDispatches(ctx context.Context, records []Record, path string) {
	if agentID, ok := AgentIDFromTranscriptPath(path); ok {
		w.attributeAgentFile(ctx, records, path, agentID)
		return
	}
	if isAntigravityTranscriptPath(path) {
		if agentID := antigravitySessionID(path); agentID != "" {
			w.attributeAgentFile(ctx, asSidechainRecords(records, agentID), path, agentID)
		}
		return
	}

	deltas, err := w.dispatchAttributor.Attribute(ctx, records)
	if err != nil {
		w.warn("harvest: attribute dispatch windows failed, this batch's dispatch figures are lost", "path", path, "error", err)
		return
	}

	for dispatchID, dd := range deltas {
		patch, err := json.Marshal(dd.patch())
		if err != nil {
			w.warn("harvest: encode dispatch metrics failed", "path", path, "dispatch_id", dispatchID, "error", err)
			continue
		}
		if err := w.deps.MergeDispatchMetrics(ctx, dispatchID, patch); err != nil {
			w.warn("harvest: merge dispatch metrics failed, this batch's figures for it are lost", "path", path, "dispatch_id", dispatchID, "error", err)
		}
	}
}

// maybeBackfillDispatchMeta is called from RunOnce's "nothing new to
// read" branch for path (F4): a batch already committed for path may
// have left w.pendingDispatchMeta[path] populated because its sidecar
// was not there yet at the time. This re-reads the sidecar and, once
// found, commits a descriptors-only patch -- MetricsPatch's zero-value
// TokenDelta contributes nothing to any sum, so this never touches, and
// never risks double-counting, the tokens that batch already committed.
// A patch is written per remembered stage-run-id/agentId pair, since a
// backfill entry has never (yet) been re-attributed and RunOnce's own
// per-file loop above builds no new Delta for this call to draw on.
//
// A GetHarvestOffset/CommitHarvestBatch round trip using the *current*
// offset as both expected and new value is deliberate, not a copy-paste
// of the ordinary commit path above: it reuses CommitHarvestBatch's own
// optimistic-concurrency guard (HarvestSink's own doc comment) to detect
// a concurrent harvester racing this same path, while never asking the
// offset to move -- this call has no new bytes to account for, only
// descriptors for tokens a past batch already committed.
//
// attributeAgentFile credits one agent-file batch's records to the
// dispatch rows agentID resolves to -- each dispatch's own usage recorded at
// the source, routed here by attributeDispatches for every
// batch AgentIDFromTranscriptPath names. The windows come from deps'
// DispatchWindowsForAgent, ordered by (started_at, id), and the per-row
// sums merge through MergeDispatchMetrics exactly as the inference
// path's do: additive batch deltas, keyed by the dispatch row's own id.
//
// An agent whose id matches no dispatch row credits nothing and says
// nothing -- an agent the dispatch protocol never recorded (a fork's
// subagents, today) has no row to touch, and the stage grain already
// counts its tokens. The failure posture is attributeDispatches' own:
// log, step over, never return -- the stage pass has already committed
// this batch by the time anything here can fail.
func (w *Watcher) attributeAgentFile(ctx context.Context, records []Record, path string, agentID string) {
	windows, err := w.deps.DispatchWindowsForAgent(ctx, agentID)
	if err != nil {
		w.warn("harvest: dispatch windows for agent failed, this batch's dispatch figures are lost", "path", path, "agent_id", agentID, "error", err)
		return
	}

	for dispatchID, dd := range attributeAgentFileRecords(windows, records) {
		patch, err := json.Marshal(dd.patch())
		if err != nil {
			w.warn("harvest: encode dispatch metrics failed", "path", path, "dispatch_id", dispatchID, "error", err)
			continue
		}
		if err := w.deps.MergeDispatchMetrics(ctx, dispatchID, patch); err != nil {
			w.warn("harvest: merge dispatch metrics failed, this batch's figures for it are lost", "path", path, "dispatch_id", dispatchID, "error", err)
		}
	}
}

// ErrNoInlineShare is InlineDispatchPatch's answer for a row the parent
// transcript's records credit nothing to and cannot measure at zero: one
// still open, already measured, or whose window the records do not span.
var ErrNoInlineShare = errors.New("harvest: no parent-transcript record falls in the inline row's window")

// InlineDispatchPatch runs the dispatch attributor over complete, a parent
// transcript's bytes, and returns the metrics patch for dispatchID's share,
// built as attributeDispatches builds one. It is the input to
// store.Store.RestampInlineDispatch: a back-filled inline row whose window's
// records were committed before the row existed, which no later batch
// re-attributes. A closed, unmeasured row the records span with no parent
// turn inside gets a zero patch; any other row the records credit nothing
// to is ErrNoInlineShare.
func InlineDispatchPatch(ctx context.Context, windows DispatchWindowSource, complete []byte, dispatchID int64) (json.RawMessage, error) {
	records := append(ParseAssistantRecords(complete), ParseSignalRecords(complete)...)
	deltas, err := NewDispatchAttributor(windows).Attribute(ctx, records)
	if err != nil {
		return nil, err
	}
	dd, ok := deltas[dispatchID]
	if !ok {
		return nil, fmt.Errorf("%w: dispatch %d", ErrNoInlineShare, dispatchID)
	}
	return json.Marshal(dd.patch())
}

// ClosedInlinePatch is InlineDispatchPatch for a closed inline row: any row
// the records credit nothing to, ErrNoInlineShare included, gets a zero
// patch, whose JSON still carries
// a "tokens" key, so the row reads measured at zero instead of unmeasured.
func ClosedInlinePatch(ctx context.Context, windows DispatchWindowSource, complete []byte, dispatchID int64) (json.RawMessage, error) {
	patch, err := InlineDispatchPatch(ctx, windows, complete, dispatchID)
	if errors.Is(err, ErrNoInlineShare) {
		return json.Marshal(MetricsPatch{})
	}
	return patch, err
}

// ponytail: fixed per-path caps; a run with more rows open at once than
// maxSettleCandidates leaves its oldest agentless rows unsettled, stamped
// reasonSettleDropped. Raise if that shows.
const (
	maxSettleCandidates = 64
	maxLaunchInstants   = 256
)

// settleClosedRows settles each begun row once it has closed and the
// harvest has read past its end: an agentless row
// with no Agent launch or denial between its begin and its end was the
// parent's own work and is stamped inline; every inline row so settled is
// re-measured over path's bytes up to committed (ClosedInlinePatch), a row
// with no share written as zero tokens. A row still open, ended after the
// batch's newest record, or not written yet is kept for a later batch.
// Failures are warned and the candidate kept.
func (w *Watcher) settleClosedRows(ctx context.Context, path string, records []Record, commands []CommandRecord, launches []AgentLaunch, denials []time.Time, committed int64) {
	var newest time.Time
	later := func(t time.Time) {
		if t.After(newest) {
			newest = t
		}
	}
	for _, r := range records {
		later(r.Timestamp)
	}
	instants := w.launchInstants[path]
	for _, l := range launches {
		later(l.Timestamp)
		instants = append(instants, l.Timestamp)
	}
	for _, d := range denials {
		later(d)
		instants = append(instants, d)
	}
	if len(instants) > maxLaunchInstants {
		instants = instants[len(instants)-maxLaunchInstants:]
	}
	w.launchInstants[path] = instants
	cands := w.settleCandidates[path]
	for _, c := range commands {
		later(c.Timestamp)
		if c.Timestamp.IsZero() {
			continue
		}
		for _, judge := range []func(string, map[string]string) (dispatchBeginEvent, bool){dispatchBeginFromInvocation, inlineBeginFromInvocation, runVerifyListBeginFromInvocation} {
			for _, ev := range judgeInvocations(c.Command, judge) {
				ev.StartedAt = c.Timestamp
				cands = append(cands, ev)
			}
		}
	}
	// A closed inline row the store still holds unmeasured is a candidate
	// whatever its begin command looked like: a shell function's `$` key
	// names no row, and a restart forgets every candidate. Only
	// the parent transcript settles them: a subagent file carries the
	// parent's sessionId, and settling over its bytes would zero the row.
	storeSessions := sessionsOf(records)
	if IsAgentTranscriptPath(path) {
		storeSessions = nil
	}
	for _, sessionID := range storeSessions {
		rows, err := w.deps.ClosedUnmeasuredInlineRows(ctx, sessionID, newest)
		if err != nil {
			w.warn("harvest: closed inline rows lookup failed, they wait", "path", path, "session_id", sessionID, "error", err)
			continue
		}
		for _, r := range rows {
			if !slices.ContainsFunc(cands, func(c dispatchBeginEvent) bool { return c.SessionToken == r.SessionToken && c.Key == r.Key }) {
				cands = append(cands, dispatchBeginEvent{SessionToken: r.SessionToken, Key: r.Key, StartedAt: r.StartedAt})
			}
		}
	}
	// The overflow trim keeps the newest by position, so order by begin.
	slices.SortStableFunc(cands, func(a, b dispatchBeginEvent) int { return a.StartedAt.Compare(b.StartedAt) })
	if len(cands) > maxSettleCandidates {
		w.markAgentlessUnattributed(ctx, path, cands[:len(cands)-maxSettleCandidates], reasonSettleDropped)
		cands = cands[len(cands)-maxSettleCandidates:]
	}
	var raw []byte
	kept := cands[:0:0]
	for _, c := range cands {
		rowID, endedAt, agentID, found, err := w.deps.DispatchEndedAt(ctx, c.SessionToken, c.Key)
		// An end before this begin is an earlier run's under the same key
		// (a second flow-guard run-verify-list run reading the first run's end
		// would settle a zero patch), so the row waits for
		// its own end.
		if err != nil || !found || endedAt.IsZero() || endedAt.After(newest) || endedAt.Before(c.StartedAt) {
			if err != nil {
				w.warn("harvest: settle lookup failed, the row waits", "path", path, "key", c.Key, "error", err)
			}
			kept = append(kept, c)
			continue
		}
		if agentID == "" {
			if slices.ContainsFunc(instants, func(at time.Time) bool { return !at.Before(c.StartedAt) && !at.After(endedAt) }) {
				continue
			}
			if _, err := w.deps.MarkDispatchInline(ctx, rowID); err != nil {
				w.warn("harvest: settle stamp failed, the row waits", "path", path, "key", c.Key, "error", err)
				kept = append(kept, c)
				continue
			}
		} else if agentID != InlineAgentID {
			continue
		}
		id, found, err := w.deps.InlineDispatchID(ctx, c.SessionToken, c.Key)
		if err != nil || !found {
			if err != nil {
				w.warn("harvest: settle inline lookup failed, the row waits", "path", path, "key", c.Key, "error", err)
				kept = append(kept, c)
			}
			continue
		}
		if raw == nil {
			if raw, err = os.ReadFile(path); err != nil || int64(len(raw)) < committed {
				w.warn("harvest: read parent transcript failed, the row waits", "path", path, "key", c.Key, "error", err)
				raw = nil
				kept = append(kept, c)
				continue
			}
			raw = raw[:committed]
		}
		patch, err := ClosedInlinePatch(ctx, w.deps, raw, id)
		if err == nil {
			err = w.deps.RestampInlineDispatch(ctx, id, patch)
		}
		if err != nil {
			w.warn("harvest: settle measure failed, the row waits", "path", path, "dispatch_id", id, "error", err)
			kept = append(kept, c)
		}
	}
	w.settleCandidates[path] = kept
}

// inlineBeginFromInvocation reads one invocation as a
// `flow record dispatch begin -agent-id inline`, a row the settle pass measures.
func inlineBeginFromInvocation(invocation string, vars map[string]string) (dispatchBeginEvent, bool) {
	if !strings.Contains(invocation, "flow record dispatch begin") {
		return dispatchBeginEvent{}, false
	}
	if id, ok := commandFlagValue(invocation, "-agent-id"); !ok || id != InlineAgentID {
		return dispatchBeginEvent{}, false
	}
	token, ok := resolvedFlagValue(invocation, "-session-token", vars)
	if !ok || strings.ContainsAny(token, "$`") {
		return dispatchBeginEvent{}, false
	}
	key, ok := resolvedFlagValue(invocation, "-key", vars)
	if !ok || strings.ContainsAny(key, "$`") {
		return dispatchBeginEvent{}, false
	}
	return dispatchBeginEvent{SessionToken: token, Key: key}, true
}

// guardArgs returns the arguments after the first call of guard name in
// fields — `flow-guard <name>`, bare or as `…/scripts/flow-guard`, or the
// `<name>.sh` spelling older transcripts still carry — and whether one was
// found.
func guardArgs(fields []string, name string) ([]string, bool) {
	for i, f := range fields {
		if f == name+".sh" || strings.HasSuffix(f, "/"+name+".sh") {
			return fields[i+1:], true
		}
		if (f == "flow-guard" || strings.HasSuffix(f, "/flow-guard")) && i+1 < len(fields) && fields[i+1] == name {
			return fields[i+2:], true
		}
	}
	return nil, false
}

// runVerifyListBeginFromInvocation reads one invocation as a
// `flow-guard run-verify-list <worktree> lint|test <change> <key> <session-token>
// <model> <effort> [<canonical-worktree>]` call: the script begins its row
// `-agent-id inline` itself, so the begin never appears in the transcript
// and only this call names the row. A `$NAME` argument resolves
// against vars as resolvedFlagValue does; a `$` or backtick left in the
// token or key refuses the invocation, as inlineBeginFromInvocation does.
func runVerifyListBeginFromInvocation(invocation string, vars map[string]string) (dispatchBeginEvent, bool) {
	args, ok := guardArgs(strings.Fields(invocation), "run-verify-list")
	if !ok {
		return dispatchBeginEvent{}, false
	}
	// A shell operator ends the call: `> /tmp/v.txt 2>&1`, `2>&1|grep …`.
	if j := slices.IndexFunc(args, func(f string) bool { return strings.ContainsAny(f, "|<>&;") }); j >= 0 {
		args = args[:j]
	}
	if (len(args) != 7 && len(args) != 8) || (args[1] != "lint" && args[1] != "test") {
		return dispatchBeginEvent{}, false
	}
	resolve := func(v string) string {
		v = strings.Trim(v, `'"`)
		if !strings.HasPrefix(v, "$") {
			return v
		}
		if r, ok := vars[strings.TrimSuffix(strings.TrimPrefix(v[1:], "{"), "}")]; ok {
			return r
		}
		return v
	}
	key, token := resolve(args[3]), resolve(args[4])
	if key == "" || token == "" || strings.ContainsAny(key+token, "$`") {
		return dispatchBeginEvent{}, false
	}
	return dispatchBeginEvent{SessionToken: token, Key: key}, true
}

// dispatchBeginEvent names the dispatch row a `flow record dispatch begin`
// command opened -- (SessionToken, Key) -- and StartedAt, the command line's
// own transcript instant.
type dispatchBeginEvent struct {
	SessionToken string
	Key          string
	StartedAt    time.Time
}

// judgeInvocations folds a Bash command's line continuations, splits it on
// newlines, `&&` and `;` (top level only: separators inside quotes or
// $(...) stay whole), records literal assignments, and hands every other
// piece to judge.
func judgeInvocations(command string, judge func(string, map[string]string) (dispatchBeginEvent, bool)) []dispatchBeginEvent {
	joined := strings.ReplaceAll(command, "\\\n", " ")
	var out []dispatchBeginEvent
	vars := map[string]string{}
	for _, fragment := range strings.Split(joined, "\n") {
		for _, joint := range splitTopLevel(fragment, "&&") {
			for _, piece := range splitTopLevel(joint, ";") {
				if name, value, ok := shellAssignment(piece); ok {
					vars[name] = value
					continue
				}
				if ev, ok := judge(piece, vars); ok {
					out = append(out, ev)
				}
			}
		}
	}
	return out
}

// splitTopLevel splits s on sep (";" or "&&"), ignoring separators inside
// quotes and $(...) / ${...} nesting -- the quoting a begin invocation's
// own arguments use. Quotes skip through skipQuoted, the same helper the
// loop scanner uses, so the two never disagree on where a quoted section
// ends. Nesting tracks its opener on a stack: `$(` closes only on `)` and
// `${` only on `}`, so `${X:-)}` cannot swallow the fragment the way a
// single depth counter let it. A backslash
// escapes the next character everywhere. Backquotes are deliberately NOT
// tracked: today's reads never look inside one (shellAssignment refuses
// backquote values), so a separator there splits exactly as it always has.
func splitTopLevel(s, sep string) []string {
	var parts []string
	var cur strings.Builder
	var closers []byte
	i := 0
	for i < len(s) {
		c := s[i]
		if c == '\'' || c == '"' {
			end := skipQuoted(s, i, -1)
			cur.WriteString(s[i:end])
			i = end
			continue
		}
		if c == '\\' && i+1 < len(s) {
			cur.WriteString(s[i : i+2])
			i += 2
			continue
		}
		if c == '$' && i+1 < len(s) && s[i+1] == '(' {
			closers = append(closers, ')')
			cur.WriteString(s[i : i+2])
			i += 2
			continue
		}
		if c == '$' && i+1 < len(s) && s[i+1] == '{' {
			closers = append(closers, '}')
			cur.WriteString(s[i : i+2])
			i += 2
			continue
		}
		if (c == ')' || c == '}') && len(closers) > 0 && closers[len(closers)-1] == c {
			closers = closers[:len(closers)-1]
			cur.WriteByte(c)
			i++
			continue
		}
		if len(closers) == 0 && strings.HasPrefix(s[i:], sep) {
			parts = append(parts, cur.String())
			cur.Reset()
			i += len(sep)
			continue
		}
		cur.WriteByte(c)
		i++
	}
	parts = append(parts, cur.String())
	return parts
}

// skipQuoted advances past a quoted section when s[i] opens one --
// single quotes to the next single quote, double quotes to the next
// unescaped double quote -- and otherwise returns i unchanged. limit is
// the exclusive bound, or -1 for len(s).
func skipQuoted(s string, i, limit int) int {
	if limit < 0 {
		limit = len(s)
	}
	if i >= limit {
		return i
	}
	if s[i] == '\'' {
		if end := strings.IndexByte(s[i+1:limit], '\''); end >= 0 {
			return i + 1 + end + 1
		}
		return limit
	}
	if s[i] == '"' {
		j := i + 1
		for j < limit {
			if s[j] == '\\' {
				j += 2
				continue
			}
			if s[j] == '"' {
				return j + 1
			}
			j++
		}
		return limit
	}
	return i
}

// beginCommandShape is what a command must contain to name a begun row: the
// begin verb itself plus the two flags that identify its row. A diagnostic
// that merely mentions one of them (a grep quoting a token) fails the shape
// and names no row.
var beginCommandShape = []string{
	"flow record dispatch begin",
	"-key",
	"-session-token",
}

// dispatchBeginFromInvocation judges one invocation's text as a dispatch
// begin the settle pass should wait on. It sees one candidate invocation,
// never the whole Bash command.
func dispatchBeginFromInvocation(invocation string, vars map[string]string) (dispatchBeginEvent, bool) {
	for _, part := range beginCommandShape {
		if !strings.Contains(invocation, part) {
			return dispatchBeginEvent{}, false
		}
	}
	token, ok := resolvedFlagValue(invocation, "-session-token", vars)
	if !ok {
		return dispatchBeginEvent{}, false
	}
	key, ok := resolvedFlagValue(invocation, "-key", vars)
	if !ok {
		return dispatchBeginEvent{}, false
	}
	// A key or token still holding a `$` or a backquote is a template, not
	// a row identity.
	if strings.ContainsAny(token, "$`") || strings.ContainsAny(key, "$`") {
		return dispatchBeginEvent{}, false
	}
	// A begin that names its own agent (-agent-id inline, or a hand-typed
	// id) opens a row the settle pass has nothing to stamp. "none" is the
	// CLI's word for an empty id.
	if id, named := commandFlagValue(invocation, "-agent-id"); named && id != "none" {
		return dispatchBeginEvent{}, false
	}
	return dispatchBeginEvent{SessionToken: token, Key: key}, true
}

// commandFlagValue reads one flag's value out of an invocation's text:
// the next whitespace-delimited token after the flag, with one layer of
// surrounding single or double quotes stripped. The flag must begin at a
// word boundary -- preceded by whitespace or the start of the text -- so
// a `-change add-keyboard-shortcuts` slug containing the substring `-key`
// is never read as a -key flag. The values a dispatcher types are
// validated literals (never a shell substitution), so this is
// deliberately not a shell parser -- a shape it cannot read yields no
// value, and no value stamps nothing. A `$`-prefixed value is returned
// as-is; resolvedFlagValue is what reads it.
func commandFlagValue(command, flag string) (string, bool) {
	offset := 0
	idx := -1
	for {
		next := strings.Index(command[offset:], flag)
		if next < 0 {
			return "", false
		}
		idx = next + offset
		if idx == 0 || command[idx-1] == ' ' || command[idx-1] == '\t' {
			break
		}
		offset = idx + 1
	}
	rest := strings.TrimLeft(command[idx+len(flag):], "	 ")
	if rest == "" {
		return "", false
	}
	end := strings.IndexAny(rest, " 	")
	if end < 0 {
		end = len(rest)
	}
	value := rest[:end]
	value = strings.Trim(value, `'"`)
	if value == "" {
		return "", false
	}
	return value, true
}

// resolvedFlagValue is commandFlagValue with one shell form read: a value
// `$NAME` or `${NAME}` takes the literal an earlier `NAME=value` in the
// same Bash command assigned, as in
// `T=mf-...; flow record dispatch begin ... -session-token $T`. A
// variable no assignment in the command names yields no value: read as
// text, `$T` names no row.
func resolvedFlagValue(command, flag string, vars map[string]string) (string, bool) {
	value, ok := commandFlagValue(command, flag)
	if !ok || !strings.HasPrefix(value, "$") {
		return value, ok
	}
	name := strings.TrimSuffix(strings.TrimPrefix(value[1:], "{"), "}")
	resolved, ok := vars[name]
	return resolved, ok
}

// shellAssignment reads one `NAME=value` statement whose value is a
// literal -- no whitespace, no `$` -- the only assignment shape
// resolvedFlagValue resolves against.
func shellAssignment(piece string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(strings.TrimSpace(piece), "=")
	if !ok || name == "" || strings.ContainsAny(value, " \t$`") {
		return "", "", false
	}
	for i, r := range name {
		if !(r == '_' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r))) {
			return "", "", false
		}
	}
	value = strings.Trim(value, `'"`)
	return name, value, value != ""
}

// noteAntigravityLaunches queues a committed batch's invokes and created
// subagents for resolveAntigravityLaunches.
func (w *Watcher) noteAntigravityLaunches(path string, invokes []agInvoke, created []string) {
	if len(invokes) > 0 {
		q := append(w.agInvokes[path], invokes...)
		w.agInvokes[path] = q[max(0, len(q)-agInvokesMax):]
	}
	now := w.now()
	for _, id := range created {
		w.agCreated[path] = append(w.agCreated[path], agCreated{convID: id, seen: now})
	}
}

// resolveAntigravityLaunches stamps each created subagent of path whose key
// is now known: the Key line opening its own transcript, which Antigravity
// often writes seconds after the "Created" line, so a subagent whose
// transcript is not readable yet waits for a later cycle. Its key leaves
// the unclaimed invokes, so no other subagent can take it. Only a
// subagent still keyless after agLaunchWait takes the oldest unclaimed
// invoke's key, with a warning: one whose prompt named no Key line only a
// key no prompt named (the Role's first word), as every prompt-named key
// belongs to the child that opens with it; one whose transcript never
// became readable, any.
func (w *Watcher) resolveAntigravityLaunches(ctx context.Context, path string) {
	pending := w.agCreated[path]
	if len(pending) == 0 {
		return
	}
	sid := antigravitySessionID(path)
	invokes := w.agInvokes[path]
	var launches []AgentLaunch
	var waiting []agCreated
	for _, c := range pending {
		key, read := antigravityChildKey(antigravitySiblingPath(path, c.convID))
		if key == "" {
			c.read = read
			waiting = append(waiting, c)
			continue
		}
		if i := slices.IndexFunc(invokes, func(v agInvoke) bool { return v.key == key }); i >= 0 {
			invokes = slices.Delete(invokes, i, i+1)
		}
		launches = append(launches, AgentLaunch{SessionID: sid, Key: key, AgentID: c.convID})
	}
	now := w.now()
	pending = waiting[:0:0]
	for _, c := range waiting {
		if now.Sub(c.seen) < agLaunchWait {
			pending = append(pending, c)
			continue
		}
		i := slices.IndexFunc(invokes, func(v agInvoke) bool { return !c.read || !v.fromPrompt })
		if i < 0 {
			w.warn("harvest: antigravity subagent names no key and no invoke is left to pair it with, its row keeps no id",
				"path", path, "agent_id", c.convID)
			continue
		}
		key := invokes[i].key
		invokes = slices.Delete(invokes, i, i+1)
		w.warn("harvest: antigravity subagent names no key, paired with the oldest unclaimed invoke",
			"path", path, "agent_id", c.convID, "key", key)
		launches = append(launches, AgentLaunch{SessionID: sid, Key: key, AgentID: c.convID})
	}
	w.agInvokes[path] = invokes
	if len(pending) == 0 {
		delete(w.agCreated, path)
	} else {
		w.agCreated[path] = pending
	}
	w.stampLaunches(ctx, path, launches)
}

// stampLaunches stamps each launch's agent id onto the dispatch row it
// names: a fix-loop launch by its loop key (stampLoopLaunches), any other by
// its Agent-tool description's key (stampKeyedLaunches). A launch naming no
// row stamps nothing -- the row keeps no id, the ordinary silence.
//
// The stamp fills only an empty agent_id (store.StampDispatchAgent's own
// contract), so a hand-typed id always wins and a replayed or duplicated
// stamp cannot corrupt a row that already carries one. A failed stamp is
// warned and stepped over: it loses that one row's automatic id and nothing
// else.
func (w *Watcher) stampLaunches(ctx context.Context, path string, launches []AgentLaunch) {
	w.stampKeyedLaunches(ctx, path, w.stampLoopLaunches(ctx, path, launches))
}

// stampKeyedLaunches stamps each launch whose description's first word
// (AgentLaunch.Key) names an empty row in its session. The failure posture
// is stampLoopLaunches': warn and step over.
func (w *Watcher) stampKeyedLaunches(ctx context.Context, path string, launches []AgentLaunch) {
	for _, launch := range launches {
		if launch.Key == "" || launch.SessionID == "" {
			continue
		}
		if launch.ToolUseID != "" {
			// A keyless dispatch's row first: its description may open with another row's key.
			stamped, err := w.deps.StampSessionDispatchAgent(ctx, launch.SessionID, "agent-"+launch.ToolUseID, launch.AgentID)
			if err == nil && stamped {
				w.creditStampedAgentFile(ctx, path, launch.AgentID)
				continue
			}
		}
		stamped, err := w.deps.StampSessionDispatchAgent(ctx, launch.SessionID, launch.Key, launch.AgentID)
		if err != nil {
			w.warn("harvest: stamp session dispatch agent failed, the row keeps no id from this launch",
				"path", path, "key", launch.Key, "agent_id", launch.AgentID, "error", err)
			continue
		}
		if stamped {
			w.creditStampedAgentFile(ctx, path, launch.AgentID)
		}
	}
}

// stampLoopLaunches stamps each fix-loop launch (AgentLaunch.LoopKey) onto
// the row its key names and returns the other launches. A loop launch's
// begin was recorded by the PreToolUse hook, so it names its row by key alone.
func (w *Watcher) stampLoopLaunches(ctx context.Context, path string, launches []AgentLaunch) []AgentLaunch {
	rest := launches[:0:0]
	for _, launch := range launches {
		if launch.LoopKey == "" {
			rest = append(rest, launch)
			continue
		}
		stamped, err := w.deps.StampLoopDispatchAgent(ctx, launch.LoopKey, launch.AgentID)
		if err != nil {
			w.warn("harvest: stamp loop dispatch agent failed, the row keeps no id from this launch",
				"path", path, "key", launch.LoopKey, "agent_id", launch.AgentID, "error", err)
			continue
		}
		if stamped {
			w.creditStampedAgentFile(ctx, path, launch.AgentID)
		}
	}
	return rest
}

// creditStampedAgentFile credits a just-stamped dispatch row with the part
// of its agent's transcript already harvested. Every batch of that file
// committed before the stamp met no window for the agent's id -- none
// carried it -- so attributeAgentFile credited nothing, and nothing
// re-reads bytes the offset has moved past: a row begun after its agent
// ran read `not measured` forever, and
// an async launch harvested ahead of its stamp lost its first batches.
// Batches after the committed offset credit the row the ordinary way.
//
// Only a row that is the agent's sole window is credited here. Where the
// agent already held a row (a resumed agent), the harvested batches were
// credited to that row, and crediting them again would count them twice.
// One edge splits rows wrongly while the total stays right: where an earlier
// run of the agent never got its id and the resume row is the first stamped,
// that earlier run's batches are credited to the resume row.
// The agent file is Claude's subagents/agent-<id>.jsonl beside the parent
// transcript -- or, for a launch a subagent made, beside the launcher's own
// file, Claude keeping every agent of a session flat in one subagents/
// directory; a path that names none is silence, like an unpaired launch.
// An Antigravity agent that already finished in those bytes has its row
// ended here too, its final response being past the committed offset.
func (w *Watcher) creditStampedAgentFile(ctx context.Context, parentPath, agentID string) {
	ag := isAntigravityTranscriptPath(parentPath)
	agentPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), subagentsDirName, "agent-"+agentID+".jsonl")
	if ag {
		agentPath = antigravitySiblingPath(parentPath, agentID)
	} else if IsAgentTranscriptPath(parentPath) {
		agentPath = filepath.Join(filepath.Dir(parentPath), "agent-"+agentID+".jsonl")
	}
	offset, found, err := w.sink.GetHarvestOffset(ctx, agentPath)
	if err != nil || !found || offset == 0 {
		return
	}
	raw, err := os.ReadFile(agentPath)
	if err != nil || int64(len(raw)) < offset {
		return
	}
	if ag {
		// Ending never double-counts, so it is not gated on the sole-window
		// rule below that guards the credit.
		end, active := antigravityAgentState(raw[:offset])
		w.syncAntigravityAgent(ctx, agentPath, end, active)
	}
	windows, err := w.deps.DispatchWindowsForAgent(ctx, agentID)
	if err != nil || len(windows) != 1 {
		return
	}
	var recs []Record
	if ag {
		recs, _, _, _ = parseAntigravityComplete(raw[:offset], agentID)
		recs = asSidechainRecords(recs, agentID)
	} else {
		recs = ParseAssistantRecords(raw[:offset])
	}
	w.attributeAgentFile(ctx, recs, agentPath, agentID)
}

// syncAntigravityAgent applies an Antigravity agent's lifecycle, read from
// its transcript at path, to its dispatch rows: end (its final response)
// ends or extends them; otherwise active (activity after an end) reopens a
// row ended before it. Both zero changes nothing. A failed write is warned
// and stepped over; sweepAntigravityEnds retries an end the next cycle.
func (w *Watcher) syncAntigravityAgent(ctx context.Context, path string, end, active time.Time) {
	if !isAntigravityTranscriptPath(path) {
		return
	}
	agentID := antigravitySessionID(path)
	if agentID == "" {
		return
	}
	switch {
	case !end.IsZero():
		if _, err := w.deps.EndAgentDispatch(ctx, agentID, end); err != nil {
			w.warn("harvest: end antigravity agent dispatch failed, the sweep retries it", "path", path, "agent_id", agentID, "error", err)
		}
	case !active.IsZero():
		if _, err := w.deps.ReopenAgentDispatch(ctx, agentID, active); err != nil {
			w.warn("harvest: reopen antigravity agent dispatch failed, the row reads ended until its next end", "path", path, "agent_id", agentID, "error", err)
		}
	}
}

// agSweepLimit bounds how many open rows one sweep looks at, and
// agSweepTail how much of each agent's transcript it reads.
const (
	agSweepLimit = 200
	agSweepTail  = 64 << 10
)

// sweepAntigravityEnds ends the open dispatch rows of Antigravity agents
// whose transcript under root already ends on a final response: rows whose
// end was harvested before the harvester read ends, or whose end write
// failed. Each cycle takes the next page of open agents after the last one
// swept, wrapping around, so rows that cannot end never starve the rest.
// Only the transcript's tail is read, and only when its size changed since
// this Watcher last swept it; a failed write is retried each cycle and
// warned once per agent.
func (w *Watcher) sweepAntigravityEnds(ctx context.Context, root string) {
	after := w.agSweepCursor
	ids, err := w.deps.OpenAgentDispatchIDs(ctx, after, agSweepLimit)
	if err != nil {
		w.warn("harvest: list open agent dispatches failed, the sweep retries next cycle", "error", err)
		return
	}
	// The page covers (after, last]; a short page covers the rest. Drop
	// cached agents in that range that are no longer open.
	last, wrapped := "", len(ids) < agSweepLimit
	if !wrapped {
		last = ids[len(ids)-1]
	}
	inPage := func(id string) bool { return id > after && (wrapped || id <= last) }
	for id := range w.agSwept {
		if inPage(id) && !slices.Contains(ids, id) {
			delete(w.agSwept, id)
		}
	}
	for id := range w.agSweepFailed {
		if inPage(id) && !slices.Contains(ids, id) {
			delete(w.agSweepFailed, id)
		}
	}
	w.agSweepCursor = last
	for _, id := range ids {
		path := filepath.Join(root, id, ".system_generated", "logs", "transcript.jsonl")
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if prev, ok := w.agSwept[id]; ok && prev == info.Size() {
			continue
		}
		tail, err := readTail(path, info.Size(), agSweepTail)
		if err != nil {
			if errors.Is(err, errTailTooLong) {
				w.agSwept[id] = info.Size()
				w.warn("harvest: sweep skips an antigravity transcript whose last line outgrows the read cap, until it grows", "agent_id", id, "path", path)
			}
			continue
		}
		if end, _ := antigravityAgentState(tail); !end.IsZero() {
			if _, err := w.deps.EndAgentDispatch(ctx, id, end); err != nil {
				if !w.agSweepFailed[id] {
					w.agSweepFailed[id] = true
					w.warn("harvest: sweep end antigravity agent dispatch failed, retried each cycle", "agent_id", id, "error", err)
				}
				continue
			}
		}
		delete(w.agSweepFailed, id)
		w.agSwept[id] = info.Size()
	}
}

// agTailMax caps how far back readTail reads for a transcript's last line.
const agTailMax = 8 << 20

// errTailTooLong is readTail's answer for a last line longer than agTailMax.
var errTailTooLong = errors.New("harvest: transcript's last line outgrows the tail read cap")

// readTail reads the complete lines in path's last n bytes (size is its
// size), reading further back while that holds only part of its last line,
// up to agTailMax.
func readTail(path string, size, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for {
		start := max(size-n, 0)
		buf := make([]byte, size-start)
		if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if start == 0 {
			return buf, nil
		}
		if i := bytes.IndexByte(buf, '\n'); i >= 0 && i < len(buf)-1 {
			return buf[i+1:], nil
		}
		if n >= agTailMax {
			return nil, errTailTooLong
		}
		n = min(n*2, agTailMax)
	}
}

// asSidechainRecords marks an Antigravity child's records as agentID's
// sidechain, their effort being the child's own served one.
func asSidechainRecords(records []Record, agentID string) []Record {
	out := make([]Record, len(records))
	for i, r := range records {
		r.IsSidechain = true
		r.EffortServed = true
		r.AgentID = agentID
		out[i] = r
	}
	return out
}

// carriedMessage is the message a path's previous committed read ended
// on, with the output and thinking counts already counted for it.
type carriedMessage struct {
	id               string
	output, thinking int64
}

// dropCarriedMessage removes the usage records repeating carried, the
// message the previous committed read of the same path ended on -- save
// the output a repeat counts over carried's, an early line's
// streaming-time count superseded, which stays as an output-only record.
func dropCarriedMessage(records []Record, carried carriedMessage) []Record {
	if carried.id == "" {
		return records
	}
	out := records[:0:0]
	for _, r := range records {
		if r.Signal == nil && r.MessageID == carried.id {
			if r.Usage.OutputTokens > carried.output {
				r.Usage = Usage{
					OutputTokens:   r.Usage.OutputTokens - carried.output,
					ThinkingTokens: max(0, r.Usage.ThinkingTokens-carried.thinking),
				}
				out = append(out, r)
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// lastCarriedMessage returns records' last usage record that carries a
// message.id as the next read's carry, its counts raised to prev's when it
// is prev's message, or prev when no record carries an id.
func lastCarriedMessage(records []Record, prev carriedMessage) carriedMessage {
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r.Signal != nil || r.MessageID == "" {
			continue
		}
		c := carriedMessage{r.MessageID, r.Usage.OutputTokens, r.Usage.ThinkingTokens}
		if c.id == prev.id {
			c.output, c.thinking = max(c.output, prev.output), max(c.thinking, prev.thinking)
		}
		return c
	}
	return prev
}

// markAgentlessUnattributed stamps reason on each dropped begin's row that
// still names no agent: nothing pairs or settles it any more, so its
// figures are lost for good. A row already named is someone else's to
// measure and is left alone.
func (w *Watcher) markAgentlessUnattributed(ctx context.Context, path string, dropped []dispatchBeginEvent, reason string) {
	for _, ev := range dropped {
		id, _, agentID, found, err := w.deps.DispatchEndedAt(ctx, ev.SessionToken, ev.Key)
		if err == nil && found && agentID == "" {
			err = w.deps.MarkDispatchUnattributed(ctx, id, reason)
		}
		if err != nil {
			w.warn("harvest: stamp a dropped row's reason failed", "path", path, "key", ev.Key, "reason", reason, "error", err)
		}
	}
}

// markAgentRowsUnattributed stamps reason on every row agentID names; a
// measured row keeps its tokens (MarkDispatchUnattributed).
func (w *Watcher) markAgentRowsUnattributed(ctx context.Context, path, agentID, reason string) {
	windows, err := w.deps.DispatchWindowsForAgent(ctx, agentID)
	for _, win := range windows {
		if err = w.deps.MarkDispatchUnattributed(ctx, win.DispatchID, reason); err != nil {
			break
		}
	}
	if err != nil {
		w.warn("harvest: stamp an agent's rows' reason failed", "path", path, "agent_id", agentID, "reason", reason, "error", err)
	}
}

// sessionsOf lists records' distinct session ids in first-seen order.
func sessionsOf(records []Record) []string {
	_, order := groupBySession(records, func(Record) bool { return true })
	return order
}

// maxOpenAgentCalls bounds one path's open agent-call set. A dispatch
// round is a handful of calls; the cap absorbs any real round plus a
// straddled one, and a set that somehow outgrows it is cleared wholesale
// rather than grown without end.
const maxOpenAgentCalls = 64

// rememberOpenAgentCalls carries one batch's still-unresolved agent
// tool_use ids into the next read, so a denial landing in a later batch
// can still be joined to its tool call. The set replaces the previous
// one -- the batch's parser already merged what was carried in -- and is
// bounded by wholesale clearing, the lossy-is-safe trade the field's own
// doc comment states.
func (w *Watcher) rememberOpenAgentCalls(path string, ids []string) {
	if len(ids) == 0 {
		delete(w.openAgentCalls, path)
		return
	}
	if len(ids) > maxOpenAgentCalls {
		delete(w.openAgentCalls, path)
		return
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	w.openAgentCalls[path] = set
}

// Still no sidecar (hasMeta false), a failure encoding or committing the
// patch, or losing the concurrency race all leave path's entry in
// w.pendingDispatchMeta untouched, so a later cycle gets another chance
// -- exactly like every other retry path in this file. Only a successful
// commit clears it.
func (w *Watcher) maybeBackfillDispatchMeta(ctx context.Context, path string) {
	pending, ok := w.pendingDispatchMeta[path]
	if !ok || len(pending) == 0 {
		return
	}

	meta, hasMeta := ReadDispatchMeta(path)
	if !hasMeta {
		// Bounded retry, mirroring resolveSessionTokens' own give-up
		// bookkeeping (F31, pass 7 of this change's own review panel): a
		// sidecar that never arrives must not be re-read forever.
		w.dispatchMetaCycles[path]++
		if w.dispatchMetaCycles[path] < maxDispatchMetaBackfillCycles {
			return // still no sidecar; try again next cycle.
		}
		w.warn("harvest: dispatch-meta sidecar unresolved after the bounded window, giving up",
			"path", path, "cycles", w.dispatchMetaCycles[path])
		w.gaveUpDispatchMeta[path] = true
		delete(w.dispatchMetaCycles, path)
		delete(w.pendingDispatchMeta, path)
		for _, agentID := range pending {
			w.markAgentRowsUnattributed(ctx, path, agentID, reasonDispatchMetaGaveUp)
		}
		return
	}
	delete(w.dispatchMetaCycles, path)

	patches := make(map[int64]json.RawMessage, len(pending))
	for stageRunID, agentID := range pending {
		depth := strconv.Itoa(meta.SpawnDepth)
		mp := MetricsPatch{
			Dispatches: map[string]DispatchBucket{
				agentID: {
					AgentType:   meta.AgentType,
					Description: meta.Description,
					Model:       meta.Model,
					SpawnDepth:  &depth,
				},
			},
		}
		patch, err := json.Marshal(mp)
		if err != nil {
			w.warn("harvest: encode dispatch-meta backfill failed, will retry", "path", path, "stage_run_id", stageRunID, "error", err)
			continue
		}
		patches[stageRunID] = patch
	}
	if len(patches) == 0 {
		return
	}

	offset, found, err := w.sink.GetHarvestOffset(ctx, path)
	if err != nil {
		w.warn("harvest: get committed offset for dispatch-meta backfill failed, will retry", "path", path, "error", err)
		return
	}

	applied, err := w.sink.CommitHarvestBatch(ctx, path, offset, found, offset, patches)
	if err != nil {
		w.warn("harvest: commit dispatch-meta backfill failed, will retry", "path", path, "error", err)
		return
	}
	if !applied {
		// Lost a race with a concurrent harvester for this file -- benign,
		// exactly like the ordinary commit path above; retry next cycle.
		return
	}

	delete(w.pendingDispatchMeta, path)

	// Price every stage run this backfill just gave a model to (F11, pass
	// 2 of this change's own review panel): the ordinary commit path's
	// own pricing pass (RunOnce, above) already ran for these stage runs
	// while this dispatch's model was still empty, and pricing.go's
	// `if db.Model == "" { continue }` skipped it -- without a pricing
	// pass here too, that dispatch's cost_usd stays permanently absent
	// even though a model is now on record for it. Deliberately after
	// the commit has reported applied, never inside it, and a pricing
	// failure is warned about rather than fatal, matching the ordinary
	// commit path's own discipline exactly (Pricer's own doc comment,
	// and the comment on that call site above).
	for stageRunID := range patches {
		if err := w.deps.Price(ctx, stageRunID); err != nil {
			w.warn("harvest: price stage run failed, will retry next cycle", "stage_run_id", stageRunID, "error", err)
		}
	}
}

// encodePatches marshals each stage run's Delta into the json.RawMessage
// shape HarvestSink.CommitHarvestBatch's deltas parameter expects: the
// whole-run total under "tokens" (Delta.Total, unchanged meaning), when
// this batch carried any, the per-model breakdown under "models"
// (Delta.Models, task 22), and, when this batch carried any, the
// per-dispatch breakdown under "dispatches" (Delta.Dispatches)
// -- each omitted entirely rather than encoded as an empty object when a
// batch attributed nothing to it, so it never masks a stage run's own
// key already holding real data from an earlier batch (json.RawMessage(nil)
// participates in no merge at all, where an encoded "models":{} would
// still be a value jsonb_deep_add has to reconcile against).
//
// meta and hasMeta are RunOnce's own single ReadDispatchMeta read of the
// transcript file this batch of deltas came from (its per-file loop,
// above) -- the descriptors every entry in every delta's Dispatches gets,
// since every record in one transcript file shares that file's own
// agentId. hasMeta
// false leaves a DispatchBucket's descriptor fields at their zero value,
// which their own omitempty tags then drop from the JSON entirely --
// never an invented "" or 0.
func encodePatches(deltas map[int64]Delta, meta DispatchMeta, hasMeta bool) (map[int64]json.RawMessage, error) {
	patches := make(map[int64]json.RawMessage, len(deltas))
	for stageRunID, delta := range deltas {
		sig := delta.Signals
		mp := MetricsPatch{Tokens: delta.Total, Speed: delta.Speed, Effort: delta.Effort, Signals: &sig}
		if len(delta.Models) > 0 {
			// A plain nil-check-and-assign, not upsertBucket (F35, pass 7
			// of this change's own review panel): mp.Models starts nil for
			// this stageRunID on every call, so there is never an existing
			// value to fold in -- upsertBucket's own "get-or-zero, mutate,
			// store back" shape reads as accumulation it never actually
			// performs here. attribute.go's two Attribute call sites keep
			// upsertBucket, correctly: those genuinely read and mutate an
			// existing value across multiple records in the same batch.
			mp.Models = make(map[string]ModelBucket, len(delta.Models))
			for model, td := range delta.Models {
				mp.Models[model] = ModelBucket{Tokens: td}
			}
		}
		if len(delta.Dispatches) > 0 {
			mp.Dispatches = make(map[string]DispatchBucket, len(delta.Dispatches))
			for agentID, td := range delta.Dispatches {
				db := DispatchBucket{Tokens: td, ModelVersion: delta.DispatchModels[agentID]}
				if s, ok := delta.DispatchSignals[agentID]; ok {
					s := s
					db.Signals = &s
				}
				if hasMeta {
					db.AgentType = meta.AgentType
					db.Description = meta.Description
					db.Model = meta.Model
					// A fresh local, not &meta.SpawnDepth directly (F5):
					// meta is one shared value for every dispatch this
					// call encodes, and while nothing here currently
					// mutates it after this point, giving each entry
					// its own addressable copy keeps that true by
					// construction rather than by the loop body never
					// changing again. strconv.Itoa converts
					// meta.SpawnDepth (a plain int, from
					// ReadDispatchMeta) to DispatchBucket's own wire
					// representation (F23: SpawnDepth is *string, per
					// that field's own doc comment in attribute.go).
					depth := strconv.Itoa(meta.SpawnDepth)
					db.SpawnDepth = &depth
				}
				mp.Dispatches[agentID] = db
			}
		}
		patch, err := json.Marshal(mp)
		if err != nil {
			return nil, fmt.Errorf("harvest: encode metrics patch for stage run %d: %w", stageRunID, err)
		}
		patches[stageRunID] = patch
	}
	return patches, nil
}

// Run calls RunOnce every interval until ctx is done. A single failed
// pass is logged and does not stop the loop -- the daemon must keep
// harvesting future transcript growth even if one pass hit a transient
// error.
func (w *Watcher) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := w.RunOnce(ctx); err != nil && w.logger != nil {
				w.logger.Warn("harvest: run failed", "error", err)
			}
		}
	}
}

func (w *Watcher) warn(msg string, args ...any) {
	if w.logger != nil {
		w.logger.Warn(msg, args...)
	}
}

// discoverTranscripts walks root recursively and returns every *.jsonl
// file found, sorted for deterministic processing order. This picks up
// both a session's own top-level file
// (~/.claude/projects/<project>/<session>.jsonl) and its per-session
// subagents/agent-*.jsonl files, which carry sidechain messages under
// the same top-level sessionId -- confirmed by reading a real
// subagents/*.jsonl file directly rather than assumed. A root that does
// not exist yet is not an error: it reads as no transcripts found,
// exactly like a machine that has not run Claude Code yet.
func discoverTranscripts(root string, match func(string) bool) ([]string, error) {
	if root == "" {
		return nil, nil
	}
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".jsonl") && (match == nil || match(path)) {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("harvest: scan transcripts root %s: %w", root, err)
	}
	sort.Strings(out)
	return out, nil
}
