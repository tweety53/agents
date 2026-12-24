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

// HarvestSink is where a batch's token deltas and the transcript's consumed byte
// offset are committed, in one atomic write: two separate writes would drop a
// batch or add it twice. Passing back the offset read lets the store guard the
// commit against a second Watcher. Defined at the consumer: this package never
// imports internal/store.
type HarvestSink interface {
	// GetHarvestOffset returns the last committed byte offset for
	// transcriptPath, and whether any batch has ever been committed for
	// it (false, with offset 0, for a transcript never seen before).
	GetHarvestOffset(ctx context.Context, transcriptPath string) (offset int64, found bool, err error)
	// CommitHarvestBatch atomically adds deltas (additive patches by stage run id,
	// may be empty) and advances transcriptPath's offset from (expectedOffset,
	// expectedFound) to newOffset. applied false with a nil error means a concurrent
	// committer moved the offset first: not a failure, re-read next cycle.
	CommitHarvestBatch(ctx context.Context, transcriptPath string, expectedOffset int64, expectedFound bool, newOffset int64, deltas map[int64]json.RawMessage) (applied bool, err error)
}

// DispatchMetricsSink merges the second attribution pass's per-dispatch deltas,
// keyed by dispatch row id. A patch is a batch's delta, never a cumulative
// total, so numeric leaves must be added, not replaced.
type DispatchMetricsSink interface {
	MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error
}

// Pricer prices one stage run's committed metrics. It is called only after
// CommitHarvestBatch reports the batch applied, never inside that transaction: a
// slow or failing pricing pass must not block the harvest.
type Pricer interface {
	Price(ctx context.Context, stageRunID int64) error
}

// maxDispatchMetaBackfillCycles bounds how many RunOnce cycles
// maybeBackfillDispatchMeta keeps re-reading one path's sidecar before
// giving up on it: a permanently missing or corrupt sidecar must not make
// this re-read the same path forever. At cmd/flowd's harvestInterval (5s)
// 60 cycles is 5 minutes.
const maxDispatchMetaBackfillCycles = 60

// reasonDispatchMetaGaveUp says why a row's figures were dropped for good,
// stamped by MarkDispatchUnattributed. internal/records renders it verbatim.
const reasonDispatchMetaGaveUp = "dispatch-meta sidecar never arrived"

// Source is one transcript source: a root to walk for *.jsonl files and the
// read and parse functions for those files' line shape.
type Source struct {
	Root string
	// Match optionally filters discovered *.jsonl paths; nil matches every *.jsonl.
	Match func(path string) bool
	// ReadNew reads path from offset to EOF, exactly ReadNewRecords'
	// contract (transcript.go): records and launches from the complete
	// portion only, the new offset covering no partial trailing line.
	ReadNew func(path string, offset int64) (Batch, error)
	// Antigravity marks an Antigravity brain root, whose agents' open rows
	// RunOnce sweeps for ends (Watcher.sweepAntigravityEnds).
	Antigravity bool
}

// NewClaudeSource builds the source over a Claude Code transcripts root
// (~/.claude/projects, or FLOW_TRANSCRIPTS_DIR's override).
func NewClaudeSource(root string) Source {
	return Source{Root: root, ReadNew: ReadNewRecords}
}

// Watcher periodically harvests the new bytes of every *.jsonl file under its
// sources' roots, committing token deltas and offset through its HarvestSink in
// one atomic call per file. It never talks to PostgreSQL directly.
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

	// seenOffsets is, per path, the offset last read up to or committed. A file
	// whose size still equals it has nothing new, so RunOnce skips the query and the
	// read. In memory only and unguarded: RunOnce never runs concurrently with itself.
	seenOffsets map[string]int64

	// lastMessageID is, per path, the last committed usage record. A read often ends
	// mid-message, so the next read's leading lines of that message are dropped, or
	// it counts twice; output beyond the count already counted is kept. Not persisted.
	lastMessageID map[string]carriedMessage

	// pendingDispatchMeta holds, per subagent transcript path, the stage run id ->
	// agentId pairs committed with no descriptors because the meta sidecar was not
	// written yet. maybeBackfillDispatchMeta spends it once nothing new is left to
	// read. In memory only: a restart loses descriptors, never tokens. Unguarded.
	pendingDispatchMeta map[string]map[int64]string

	// dispatchMetaCycles and gaveUpDispatchMeta bound the backfill retry per path:
	// after maxDispatchMetaBackfillCycles without a sidecar, the path is given up
	// and its pending entries dropped and never re-added. Not persisted or guarded.
	dispatchMetaCycles map[string]int
	gaveUpDispatchMeta map[string]bool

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

// NewWatcher builds a Watcher over sources, sink and attributor. It panics on a
// nil deps rather than silently pricing and charging nothing; pass
// harvest.NoDeps{} to opt out. logger may be nil.
func NewWatcher(sources []Source, sink HarvestSink, attributor *Attributor, deps Deps, logger *slog.Logger) *Watcher {
	if deps == nil {
		panic("harvest.NewWatcher: deps is nil; pass harvest.NoDeps{} to opt out explicitly")
	}
	return &Watcher{
		sources:             sources,
		sink:                sink,
		attributor:          attributor,
		deps:                deps,
		logger:              logger,
		seenOffsets:         make(map[string]int64),
		lastMessageID:       make(map[string]carriedMessage),
		pendingDispatchMeta: make(map[string]map[int64]string),
		dispatchMetaCycles:  make(map[string]int),
		gaveUpDispatchMeta:  make(map[string]bool),
		agSwept:             make(map[string]int64),
		agSweepFailed:       make(map[string]bool),
		agInvokes:           make(map[string][]agInvoke),
		agCreated:           make(map[string][]agCreated),
		now:                 time.Now,
	}
}

// RunOnce performs one scan-and-harvest pass and returns the number of files
// whose new records were committed. One file's failure is logged and skipped;
// nothing of it changes before CommitHarvestBatch succeeds, so the next pass
// retries without loss or double count. applied=false is a lost race, not a
// failure.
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

			// A size equal to the offset last seen committed means nothing new to read,
			// so only the late-sidecar backfill runs.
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

			batch, err := set.source.ReadNew(path, offset)
			if err != nil {
				w.warn("harvest: read transcript failed, will retry", "path", path, "error", err)
				continue
			}
			records, launches, newOffset := batch.Records, batch.Launches, batch.NewOffset
			read := records
			records = dropCarriedMessage(records, w.lastMessageID[path])

			if newOffset == offset {
				// Nothing new since last time, but a sidecar an earlier batch could not
				// find may have landed since.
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

			// A subagent transcript's records all share one agentId, so this one
			// sidecar read serves every dispatch entry in the batch. With no sidecar,
			// encodePatches omits the descriptors.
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

			// The dispatch-grain pass runs only after the batch reported applied: a
			// batch refused or lost is re-read next cycle, and merging now would add
			// its dispatch deltas twice.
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

			// hasMeta true: descriptors landed, so pending entries they cover are
			// stale. hasMeta false: record the dispatches for
			// maybeBackfillDispatchMeta to revisit.
			if hasMeta {
				// Clear only the entries this batch delivered descriptors for, never
				// the whole per-path map: deltas can be empty (a batch with no
				// assistant records), and wiping then would lose an earlier batch's
				// pending descriptors for good.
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
				// Never re-add an entry for a path already given up on. Only a
				// subagents/ transcript can have a sidecar, so no other path is
				// remembered.
				for stageRunID, delta := range deltas {
					for agentID := range delta.Dispatches {
						if w.pendingDispatchMeta[path] == nil {
							w.pendingDispatchMeta[path] = make(map[int64]string)
						}
						w.pendingDispatchMeta[path][stageRunID] = agentID
					}
				}
			}

			// Price after the commit has applied, never inside it. A pricing failure
			// is logged and skipped: the metrics are durable, and the batch is not
			// retried.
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

// attributeDispatches credits a batch to the dispatch rows of the agent whose
// transcript path is; a session transcript names no dispatch. Failures are
// logged, never returned: the stage pass has committed, and a failed merge loses
// that batch's dispatch figures, accepted so the stage commit never waits on it.
func (w *Watcher) attributeDispatches(ctx context.Context, records []Record, path string) {
	if agentID, ok := AgentIDFromTranscriptPath(path); ok {
		w.attributeAgentFile(ctx, records, path, agentID)
		return
	}
	if isAntigravityTranscriptPath(path) {
		if agentID := antigravitySessionID(path); agentID != "" {
			w.attributeAgentFile(ctx, asSidechainRecords(records, agentID), path, agentID)
		}
	}
}

// attributeAgentFile credits one agent-file batch to agentID's dispatch rows,
// whose windows come ordered by (started_at, id), merging additive deltas by row
// id. An agent with no row credits nothing: the stage grain already counts it.
// Failures are logged, never returned.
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

// resolveAntigravityLaunches stamps path's created subagents from the Key line
// opening each one's transcript, waiting while it is unreadable; a claimed key
// leaves the unclaimed invokes. After agLaunchWait a keyless subagent takes the
// oldest unclaimed invoke's key, with a warning: one that named no Key line only
// a key no prompt named, one never readable any key.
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

// stampLaunches stamps each launch's agent id onto the row it names, by loop key
// or else by description key. Only an empty agent_id is filled, so a hand-typed
// id wins and a replayed stamp is harmless. A failed stamp is warned and skipped.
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

// creditStampedAgentFile credits a just-stamped row with its agent's already
// committed bytes, which nothing re-reads, and ends a finished Antigravity row.
// Only a row that is the agent's sole window is credited, or a resumed agent's
// batches would count twice. If an earlier run never got its id, its batches go
// to the resume row. A missing agent file is silent.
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
		recs, _, _ = parseAntigravityComplete(raw[:offset], agentID)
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

// sweepAntigravityEnds ends open dispatch rows of Antigravity agents whose
// transcript already ends on a final response. It pages through open agents,
// wrapping, so rows that cannot end never starve the rest; it reads a tail only
// on a size change, retries a failed write and warns once per agent.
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

// maybeBackfillDispatchMeta commits a descriptors-only patch (zero TokenDelta,
// so nothing sums twice) once path's sidecar has arrived. It commits with the
// current offset as both expected and new, to detect a racing harvester without
// moving it. Only a successful commit clears the pending entry.
func (w *Watcher) maybeBackfillDispatchMeta(ctx context.Context, path string) {
	pending, ok := w.pendingDispatchMeta[path]
	if !ok || len(pending) == 0 {
		return
	}

	meta, hasMeta := ReadDispatchMeta(path)
	if !hasMeta {
		// Bounded retry: a sidecar that never arrives must not be re-read forever.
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

	// Price the backfilled stage runs: the pricing pass at commit time skipped
	// these dispatches for want of a model. As there, after the commit, and a
	// failure only warns.
	for stageRunID := range patches {
		if err := w.deps.Price(ctx, stageRunID); err != nil {
			w.warn("harvest: price stage run failed, will retry next cycle", "stage_run_id", stageRunID, "error", err)
		}
	}
}

// encodePatches marshals each Delta into CommitHarvestBatch's patch shape:
// "tokens", "models" and "dispatches", each omitted when empty rather than
// encoded as {}. meta describes the batch's one transcript file, so every
// dispatch entry gets it; when hasMeta is false the descriptors are omitted.
func encodePatches(deltas map[int64]Delta, meta DispatchMeta, hasMeta bool) (map[int64]json.RawMessage, error) {
	patches := make(map[int64]json.RawMessage, len(deltas))
	for stageRunID, delta := range deltas {
		sig := delta.Signals
		mp := MetricsPatch{Tokens: delta.Total, Speed: delta.Speed, Effort: delta.Effort, Signals: &sig}
		if len(delta.Models) > 0 {
			// Plain assignment: mp.Models starts nil on every call, so there is
			// nothing to accumulate.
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
					// A fresh local per entry, so no two dispatches share meta's
					// SpawnDepth.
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

// discoverTranscripts returns every *.jsonl file under root, sorted, including
// per-session subagents/agent-*.jsonl files, which carry the parent's sessionId.
// A root that does not exist yet yields none, not an error.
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
