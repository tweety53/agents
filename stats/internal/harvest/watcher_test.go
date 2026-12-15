package harvest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
)

// copyFixtureInto copies the fixture at srcPath into dir under name.
func copyFixtureInto(t *testing.T, dir, name, srcPath string) string {
	t.Helper()
	dst := filepath.Join(dir, name)
	writeFile(t, dst, string(readFixture(t, srcPath)))
	return dst
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s for append: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("append to %s: %v", path, err)
	}
}

func appendFixture(t *testing.T, path, fixturePath string) {
	t.Helper()
	appendFile(t, path, string(readFixture(t, fixturePath)))
}

// openWindowForMainSession is one window covering every timestamp the
// fixtures carry for mainSessionID.
func openWindowForMainSession(stageRunID int64) map[string][]harvest.Window {
	return map[string][]harvest.Window{
		mainSessionID: {{StageRunID: stageRunID, SessionID: mainSessionID, StartedAt: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)}},
	}
}

// newRig is a Watcher over dir with a fresh fake sink and stage run 1's
// open window for mainSessionID.
func newRig(dir string, deps harvest.Deps) (*harvest.Watcher, *fakeHarvestSink) {
	sink := newFakeHarvestSink()
	windows := &fakeWindowSource{bySession: openWindowForMainSession(1)}
	return harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), deps, nil), sink
}

func runOnce(t *testing.T, w *harvest.Watcher) int {
	t.Helper()
	touched, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return touched
}

// transcriptLine is one assistant line of session; input > 0 adds usage and
// command != "" adds a Bash tool_use.
func transcriptLine(session string, input int, command string) string {
	msg := `"model":"claude-opus-5"`
	if input > 0 {
		msg += fmt.Sprintf(`,"usage":{"input_tokens":%d,"output_tokens":1}`, input)
	}
	if command != "" {
		enc, _ := json.Marshal(command)
		msg += `,"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(enc) + `}}]`
	}
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":%q,"message":{%s}}`+"\n", session, msg)
}

// fakeHarvestSink is an in-memory HarvestSink: a batch's offset advance and
// deltas apply together or not at all, and a stale (expectedOffset,
// expectedFound) applies nothing and returns (false, nil), as the store does.
type fakeHarvestSink struct {
	offsets        map[string]int64
	totals         map[int64]harvest.TokenDelta
	modelTotals    map[int64]map[string]harvest.TokenDelta
	dispatchTotals map[int64]map[string]harvest.DispatchBucket

	commitCount     int
	failNextCommits int
	lastRecordAt    map[string]time.Time
	failGetOffset   bool
	forceLoseRace   bool
}

func newFakeHarvestSink() *fakeHarvestSink {
	return &fakeHarvestSink{
		offsets:        map[string]int64{},
		totals:         map[int64]harvest.TokenDelta{},
		modelTotals:    map[int64]map[string]harvest.TokenDelta{},
		dispatchTotals: map[int64]map[string]harvest.DispatchBucket{},
		lastRecordAt:   map[string]time.Time{},
	}
}

func (s *fakeHarvestSink) GetHarvestOffset(_ context.Context, path string) (int64, bool, error) {
	if s.failGetOffset {
		return 0, false, errors.New("fake sink: get offset unavailable")
	}
	off, ok := s.offsets[path]
	return off, ok, nil
}

func (s *fakeHarvestSink) CommitHarvestBatch(_ context.Context, path string, expectedOffset int64, expectedFound bool, newOffset int64, deltas map[int64]json.RawMessage, lastRecordAt time.Time) (bool, error) {
	if s.failNextCommits > 0 {
		s.failNextCommits--
		return false, errors.New("fake sink: commit unavailable")
	}
	if s.forceLoseRace {
		s.forceLoseRace = false
		return false, nil
	}
	if curOffset, curFound := s.offsets[path]; curFound != expectedFound || (expectedFound && curOffset != expectedOffset) {
		return false, nil
	}

	s.commitCount++
	if lastRecordAt.After(s.lastRecordAt[path]) {
		s.lastRecordAt[path] = lastRecordAt
	}
	for stageRunID, patch := range deltas {
		var mp harvest.MetricsPatch
		if err := json.Unmarshal(patch, &mp); err != nil {
			return false, err
		}
		t := s.totals[stageRunID]
		addBucket(&t.Main, mp.Tokens.Main)
		addBucket(&t.Sidechain, mp.Tokens.Sidechain)
		s.totals[stageRunID] = t

		for model, bucket := range mp.Models {
			if s.modelTotals[stageRunID] == nil {
				s.modelTotals[stageRunID] = map[string]harvest.TokenDelta{}
			}
			td := s.modelTotals[stageRunID][model]
			addBucket(&td.Main, bucket.Tokens.Main)
			addBucket(&td.Sidechain, bucket.Tokens.Sidechain)
			s.modelTotals[stageRunID][model] = td
		}

		for agentID, bucket := range mp.Dispatches {
			if s.dispatchTotals[stageRunID] == nil {
				s.dispatchTotals[stageRunID] = map[string]harvest.DispatchBucket{}
			}
			db := s.dispatchTotals[stageRunID][agentID]
			addBucket(&db.Tokens.Main, bucket.Tokens.Main)
			addBucket(&db.Tokens.Sidechain, bucket.Tokens.Sidechain)
			if bucket.AgentType != "" {
				db.AgentType = bucket.AgentType
			}
			if bucket.Description != "" {
				db.Description = bucket.Description
			}
			if bucket.Model != "" {
				db.Model = bucket.Model
			}
			if bucket.SpawnDepth != nil {
				db.SpawnDepth = bucket.SpawnDepth
			}
			s.dispatchTotals[stageRunID][agentID] = db
		}
	}
	s.offsets[path] = newOffset
	return true, nil
}

func addBucket(dst *harvest.Bucket, src harvest.Bucket) {
	dst.Input += src.Input
	dst.Output += src.Output
	dst.CacheCreation += src.CacheCreation
	dst.CacheRead += src.CacheRead
	dst.Thinking += src.Thinking
}

var _ harvest.HarvestSink = (*fakeHarvestSink)(nil)

func TestNewWatcherPanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(t.TempDir())}, newFakeHarvestSink(), harvest.NewAttributor(nil), nil, nil)
	}()
	if msg, ok := recovered.(string); !ok || !strings.Contains(msg, "deps") {
		t.Fatalf("NewWatcher recovered %v (%T), want a string panic naming \"deps\"", recovered, recovered)
	}
}

// A real Watcher over real files needs no database: it commits the batch's
// total and, under the model's key, the same figure (every fixture record is
// claude-opus-5), pricing nothing when no pricer is wired.
func TestHarvestNeedsNoDatabase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	w, sink := newRig(dir, harvest.NoDeps{})
	if touched := runOnce(t, w); touched != 1 {
		t.Fatalf("RunOnce touched %d files, want 1", touched)
	}
	if got := sink.totals[1].Main.Input; got != 109 {
		t.Errorf("tokens.main.input = %v, want 109", got)
	}
	if got := sink.modelTotals[1]["claude-opus-5"].Main.Input; got != 109 {
		t.Errorf("models[claude-opus-5].main.input = %v, want the whole-run total 109", got)
	}
}

// Re-running over an unchanged file adds nothing, whether on the same
// Watcher or on a fresh one reading the offset the first left in the sink.
func TestRunsOverAnAlreadyHarvestedFileAddNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	w, sink := newRig(dir, harvest.NoDeps{})
	runOnce(t, w)
	commits := sink.commitCount
	if commits == 0 {
		t.Fatal("first RunOnce committed nothing")
	}
	// The commit carries the batch's latest record instant.
	if got, want := sink.lastRecordAt[filepath.Join(dir, "session.jsonl")], time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("lastRecordAt = %v, want %v", got, want)
	}

	fresh := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink,
		harvest.NewAttributor(&fakeWindowSource{bySession: openWindowForMainSession(1)}), harvest.NoDeps{}, nil)
	for name, watcher := range map[string]*harvest.Watcher{"same watcher": w, "fresh watcher": fresh} {
		if touched := runOnce(t, watcher); touched != 0 {
			t.Fatalf("%s touched %d files, want 0", name, touched)
		}
	}
	if sink.commitCount != commits || sink.totals[1].Main.Input != 109 {
		t.Fatalf("commits = %d (want %d), main input = %d (want 109): nothing may be added twice", sink.commitCount, commits, sink.totals[1].Main.Input)
	}
}

// A failed commit leaves the offset where it was, so the next cycle retries
// the identical batch and applies it exactly once.
func TestFailedCommitLeavesOffsetUnadvancedAndIsRetried(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	w, sink := newRig(dir, harvest.NoDeps{})
	sink.failNextCommits = 1

	if touched := runOnce(t, w); touched != 0 || sink.commitCount != 0 {
		t.Fatalf("failing cycle: touched %d, commits %d, want 0 and 0", touched, sink.commitCount)
	}
	if _, found, _ := sink.GetHarvestOffset(context.Background(), path); found {
		t.Fatal("an offset was recorded despite the commit failing")
	}
	if touched := runOnce(t, w); touched != 1 || sink.commitCount != 1 {
		t.Fatalf("retry: touched %d, commits %d, want 1 and 1", touched, sink.commitCount)
	}
	if got := sink.totals[1].Main.Input; got != 109 {
		t.Fatalf("tokens.main.input after the retry = %v, want 109 (applied exactly once)", got)
	}
}

// Main-thread bytes commit, the store goes down for three cycles while
// sidechain bytes arrive, then recovers: totals match one uninterrupted run
// (main input 109, sidechain 8) with exactly two successful commits.
func TestOutageAcrossSeveralCyclesThenRecoveryMatchesCleanRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	w, sink := newRig(dir, harvest.NoDeps{})
	runOnce(t, w)
	if sink.commitCount != 1 || sink.totals[1].Main.Input != 109 {
		t.Fatalf("initial run: commits %d, main input %d, want 1 and 109", sink.commitCount, sink.totals[1].Main.Input)
	}

	appendFixture(t, path, sidechainFixture)
	sink.failNextCommits = 3
	for range 3 {
		runOnce(t, w)
	}
	if sink.commitCount != 1 {
		t.Fatalf("commits during the outage = %d, want still 1", sink.commitCount)
	}
	runOnce(t, w) // recovery
	runOnce(t, w) // settled: adds nothing further
	got := sink.totals[1]
	if sink.commitCount != 2 || got.Main != (harvest.Bucket{Input: 109, Output: 1650, CacheCreation: 33063, CacheRead: 109042}) ||
		got.Sidechain != (harvest.Bucket{Input: 8, Output: 125, CacheCreation: 35348, CacheRead: 77676}) {
		t.Errorf("after recovery: commits %d, totals %+v, want 2 commits matching a clean run", sink.commitCount, got)
	}
}

func TestDiscoverTranscriptsFindsNestedSubagentFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	copyFixtureInto(t, dir, filepath.Join("session", "subagents", "agent-abc123.jsonl"), sidechainFixture)
	w, sink := newRig(dir, harvest.NoDeps{})
	if touched := runOnce(t, w); touched != 2 {
		t.Fatalf("RunOnce touched %d files, want 2 (session file and nested subagent file)", touched)
	}
	if got := sink.totals[1].Sidechain.Input; got != 8 {
		t.Errorf("tokens.sidechain.input = %v, want 8 (from the nested file)", got)
	}
}

// subagentRig is a Watcher over a session plus one subagent transcript;
// writeMeta writes (or later adds) the subagent's .meta.json sidecar.
func subagentRig(t *testing.T, deps harvest.Deps) (w *harvest.Watcher, sink *fakeHarvestSink, subPath string) {
	t.Helper()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	subPath = copyFixtureInto(t, dir, filepath.Join("session", "subagents", "agent-abc123.jsonl"), sidechainFixture)
	w, sink = newRig(dir, deps)
	return w, sink, subPath
}

func writeMeta(t *testing.T, subPath, metaJSON string) {
	t.Helper()
	writeFile(t, strings.TrimSuffix(subPath, ".jsonl")+".meta.json", metaJSON)
}

// The sidecar's descriptors travel with the dispatch's tokens through one
// commit; a genuine spawnDepth 0 stays a present "0"; with no sidecar every
// descriptor stays absent, never invented.
func TestEncodePatchesCarriesDispatchDescriptors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, meta string
		want       harvest.DispatchBucket
		wantDepth  string // "" = absent
	}{
		{"all descriptors", `{"agentType":"general-purpose","description":"Implement Task 3","model":"claude-sonnet-5","spawnDepth":1}`,
			harvest.DispatchBucket{AgentType: "general-purpose", Description: "Implement Task 3", Model: "claude-sonnet-5"}, "1"},
		{"spawn depth zero", `{"agentType":"general-purpose","description":"Top","model":"claude-sonnet-5","spawnDepth":0}`,
			harvest.DispatchBucket{AgentType: "general-purpose", Description: "Top", Model: "claude-sonnet-5"}, "0"},
		{"no sidecar", "", harvest.DispatchBucket{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, sink, subPath := subagentRig(t, harvest.NoDeps{})
			if tc.meta != "" {
				writeMeta(t, subPath, tc.meta)
			}
			runOnce(t, w)
			db, ok := sink.dispatchTotals[1]["agent-example0001"] // the fixture lines' own agentId
			if !ok {
				t.Fatalf("no dispatches[agent-example0001] committed: %v", sink.dispatchTotals)
			}
			var depth string
			if db.SpawnDepth != nil {
				depth = *db.SpawnDepth
			}
			if db.Tokens.Sidechain.Input != 8 || db.AgentType != tc.want.AgentType || db.Description != tc.want.Description || db.Model != tc.want.Model || depth != tc.wantDepth || (tc.wantDepth == "") != (db.SpawnDepth == nil) {
				t.Errorf("dispatch = %+v (spawn depth %v), want sidechain input 8, descriptors %+v, spawn depth %q", db, db.SpawnDepth, tc.want, tc.wantDepth)
			}
		})
	}
}

// signals.main.context_end rides as a JSON string, so jsonb_deep_add's
// numeric summing cannot add successive context sizes together.
func TestEncodePatchesCarriesSignals(t *testing.T) {
	t.Parallel()
	deltas := map[int64]harvest.Delta{1: {
		Signals: harvest.SignalsDelta{
			Main:      harvest.Signals{Turns: 2, ContextEnd: "11030"},
			Sidechain: harvest.Signals{ToolCallsTotal: 3},
		},
		Dispatches:      map[string]harvest.TokenDelta{"agent-x": {}},
		DispatchSignals: map[string]harvest.Signals{"agent-x": {Turns: 1}},
	}}
	patches, err := harvest.EncodePatchesForTest(deltas, harvest.DispatchMeta{}, false)
	if err != nil {
		t.Fatalf("encodePatches: %v", err)
	}
	var mp harvest.MetricsPatch
	if err := json.Unmarshal(patches[1], &mp); err != nil || mp.Signals == nil {
		t.Fatalf("patch %s: err %v, want signals", patches[1], err)
	}
	if mp.Signals.Main.Turns != 2 || mp.Signals.Main.ContextEnd != "11030" || mp.Signals.Sidechain.ToolCallsTotal != 3 {
		t.Errorf("signals = %+v, want main turns 2 / context_end 11030 and sidechain tool calls 3", mp.Signals)
	}
	if db := mp.Dispatches["agent-x"]; db.Signals == nil || db.Signals.Turns != 1 {
		t.Errorf("dispatches[agent-x].signals = %v, want turns 1", db.Signals)
	}
	var raw struct {
		Signals struct {
			Main map[string]json.RawMessage `json:"main"`
		} `json:"signals"`
	}
	if err := json.Unmarshal(patches[1], &raw); err != nil {
		t.Fatal(err)
	}
	if got := string(raw.Signals.Main["context_end"]); got != `"11030"` {
		t.Errorf("signals.main.context_end raw JSON = %s, want a quoted string", got)
	}
}

// With the sidecar present from the start, every ordinary re-send keeps one
// constant spawn_depth. The commit count proves each cycle really committed
// (RunOnce swallows a failed commit, so a stable value alone proves nothing).
func TestSpawnDepthStaysConstantAcrossOrdinaryReSends(t *testing.T) {
	t.Parallel()
	w, sink, subPath := subagentRig(t, harvest.NoDeps{})
	writeMeta(t, subPath, `{"agentType":"general-purpose","description":"Recurring","model":"claude-sonnet-5","spawnDepth":1}`)
	runOnce(t, w)
	for range 2 {
		appendFixture(t, subPath, sidechainFixture)
		runOnce(t, w)
	}
	if sink.commitCount != 4 { // two files in cycle 1, then one sidechain commit per re-send
		t.Fatalf("commitCount = %d, want 4: a lower count means a commit silently failed", sink.commitCount)
	}
	if db := sink.dispatchTotals[1]["agent-example0001"]; db.SpawnDepth == nil || *db.SpawnDepth != "1" {
		t.Errorf("spawn_depth after 3 sends = %v, want \"1\" (constant, never summed)", db.SpawnDepth)
	}
}

// A sidecar written after its transcript was fully harvested is backfilled
// on a later quiet cycle, leaves the tokens untouched and prices the stage
// run once more now a model is on record.
func TestBackfillsDispatchMetaWhenSidecarArrivesLate(t *testing.T) {
	t.Parallel()
	pricer := &fakePricer{}
	w, sink, subPath := subagentRig(t, pricingDeps{p: pricer})
	runOnce(t, w)
	if db := sink.dispatchTotals[1]["agent-example0001"]; db.Tokens.Sidechain.Input != 8 || db.AgentType != "" || db.SpawnDepth != nil {
		t.Fatalf("cycle 1: dispatch = %+v, want tokens 8 and no descriptors", db)
	}
	baseline := len(pricer.priced)
	runOnce(t, w) // still no sidecar: nothing to backfill or price
	if len(pricer.priced) != baseline {
		t.Fatalf("priced %v after a quiet cycle, want still %d calls", pricer.priced, baseline)
	}

	writeMeta(t, subPath, `{"agentType":"general-purpose","description":"Late sidecar","model":"claude-sonnet-5","spawnDepth":1}`)
	runOnce(t, w)
	db := sink.dispatchTotals[1]["agent-example0001"]
	if db.AgentType != "general-purpose" || db.Description != "Late sidecar" || db.Model != "claude-sonnet-5" || db.SpawnDepth == nil || *db.SpawnDepth != "1" || db.Tokens.Sidechain.Input != 8 {
		t.Errorf("after backfill dispatch = %+v, want descriptors landed and tokens still 8", db)
	}
	if len(pricer.priced) != baseline+1 || pricer.priced[baseline] != 1 {
		t.Errorf("priced = %v, want one more call for stage run 1 after the backfill commit", pricer.priced)
	}
}

// A batch with new bytes but no assistant records delivers no descriptors
// and must not wipe an earlier batch's still-pending backfill.
func TestBackfillSurvivesAnInterveningBatchWithNoDispatchDescriptors(t *testing.T) {
	t.Parallel()
	w, sink, subPath := subagentRig(t, harvest.NoDeps{})
	runOnce(t, w)
	writeMeta(t, subPath, `{"agentType":"general-purpose","description":"Late sidecar","model":"claude-sonnet-5","spawnDepth":1}`)

	appendFile(t, subPath, `{"isSidechain":true,"agentId":"agent-example0001","attachment":{"type":"deferred_tools_delta"},"type":"attachment","timestamp":"2026-01-01T00:05:04.000Z","sessionId":"session-main-a1b2c3"}`+"\n")
	runOnce(t, w)
	if db := sink.dispatchTotals[1]["agent-example0001"]; db.Tokens.Sidechain.Input != 8 || db.AgentType != "" {
		t.Fatalf("intervening batch: dispatch = %+v, want tokens 8 and descriptors still absent", db)
	}

	runOnce(t, w) // the quiet cycle that backfills
	db := sink.dispatchTotals[1]["agent-example0001"]
	if db.AgentType != "general-purpose" || db.Model != "claude-sonnet-5" || db.SpawnDepth == nil || *db.SpawnDepth != "1" || db.Tokens.Sidechain.Input != 8 {
		t.Errorf("after backfill dispatch = %+v, want the pending entry to have survived with tokens unchanged", db)
	}
}

// fakePricer records every stage run id it is asked to price; failIDs makes
// those ids fail.
type fakePricer struct {
	priced  []int64
	failIDs map[int64]bool
}

func (p *fakePricer) Price(_ context.Context, stageRunID int64) error {
	p.priced = append(p.priced, stageRunID)
	if p.failIDs[stageRunID] {
		return errors.New("fake pricer: pricing unavailable")
	}
	return nil
}

var _ harvest.Pricer = (*fakePricer)(nil)

// pricingDeps is harvest.NoDeps plus a Pricer.
type pricingDeps struct {
	harvest.NoDeps
	p harvest.Pricer
}

func (d pricingDeps) Price(ctx context.Context, stageRunID int64) error {
	return d.p.Price(ctx, stageRunID)
}

// sessionBinderDeps is harvest.NoDeps plus a SessionTokenBinder; every
// method is an explicit override so it wins over NoDeps' promoted no-op.
type sessionBinderDeps struct {
	harvest.NoDeps
	binder harvest.SessionTokenBinder
}

func (d sessionBinderDeps) UnresolvedSessionTokens(ctx context.Context) (map[int64]string, error) {
	return d.binder.UnresolvedSessionTokens(ctx)
}

func (d sessionBinderDeps) BindSession(ctx context.Context, sessionToken string, sessionID string) (int64, error) {
	return d.binder.BindSession(ctx, sessionToken, sessionID)
}

func (d sessionBinderDeps) RecordSessionTokenGiveUp(ctx context.Context, token, reason string, at time.Time) error {
	return d.binder.RecordSessionTokenGiveUp(ctx, token, reason, at)
}

func (d sessionBinderDeps) PersistedGiveUps(ctx context.Context) ([]harvest.GiveUp, error) {
	return d.binder.PersistedGiveUps(ctx)
}

func (d sessionBinderDeps) MarkDispatchesUnattributed(ctx context.Context, token, reason string, candidates int) error {
	return d.binder.MarkDispatchesUnattributed(ctx, token, reason, candidates)
}

// sessionBinderAndDispatchDeps adds the dispatch-grain pass's dependencies.
type sessionBinderAndDispatchDeps struct {
	sessionBinderDeps
	windows harvest.DispatchWindowSource
	sink    harvest.DispatchMetricsSink
}

func (d sessionBinderAndDispatchDeps) DispatchWindowsForSession(ctx context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	return d.windows.DispatchWindowsForSession(ctx, sessionID)
}

func (d sessionBinderAndDispatchDeps) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	return d.sink.MergeDispatchMetrics(ctx, dispatchID, patch)
}

// Pricing rides on "this batch committed": once per touched stage run, never
// again for an empty cycle, never for a lost race, and a failing Price
// neither fails RunOnce nor stops the other runs being priced.
func TestRunOncePricesTouchedStageRunsAfterCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	pricer := &fakePricer{}
	w, _ := newRig(dir, pricingDeps{p: pricer})
	runOnce(t, w)
	runOnce(t, w)
	if !slices.Equal(pricer.priced, []int64{1}) {
		t.Fatalf("priced = %v, want exactly [1]: once after the batch committed, not again for an empty cycle", pricer.priced)
	}
}

func TestLostRaceSkipsCountAndPricing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	pricer := &fakePricer{}
	w, sink := newRig(dir, pricingDeps{p: pricer})
	sink.forceLoseRace = true
	if touched := runOnce(t, w); touched != 0 || len(pricer.priced) != 0 || sink.commitCount != 0 {
		t.Errorf("touched %d, priced %v, commits %d, want 0, none and 0 for a batch this call never committed", touched, pricer.priced, sink.commitCount)
	}
}

func TestPricingFailureIsNotFatal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
	copyFixtureInto(t, dir, filepath.Join("session", "subagents", "agent-abc123.jsonl"), sidechainFixture)
	pricer := &fakePricer{failIDs: map[int64]bool{1: true}}
	w, sink := newRig(dir, pricingDeps{p: pricer})
	if touched := runOnce(t, w); touched != 2 {
		t.Fatalf("RunOnce touched %d files, want 2 (both committed despite the pricing failure)", touched)
	}
	if len(pricer.priced) != 2 || sink.totals[1].Main.Input != 109 {
		t.Errorf("priced = %v, main input = %d, want 2 attempts and totals landed", pricer.priced, sink.totals[1].Main.Input)
	}
}

// ---- session-token resolution ----

// crossedTokenRun is one stage run inside fakeSessionTokenStore.
type crossedTokenRun struct {
	sessionToken string
	sessionID    *string
	startedAt    time.Time
}

// noopGiveUpRecorder satisfies the give-up methods of SessionTokenBinder for
// fakes whose tests never drive a give-up.
type noopGiveUpRecorder struct{}

func (noopGiveUpRecorder) RecordSessionTokenGiveUp(_ context.Context, _, _ string, _ time.Time) error {
	return nil
}

func (noopGiveUpRecorder) PersistedGiveUps(_ context.Context) ([]harvest.GiveUp, error) {
	return nil, nil
}

func (noopGiveUpRecorder) MarkDispatchesUnattributed(_ context.Context, _, _ string, _ int) error {
	return nil
}

// fakeSessionTokenStore is both SessionTokenBinder and WindowSource over one
// runs map, so a run's window exists only once its session is bound, as with
// the real stage_runs table.
type fakeSessionTokenStore struct {
	noopGiveUpRecorder
	runs map[int64]*crossedTokenRun
}

func (f *fakeSessionTokenStore) UnresolvedSessionTokens(_ context.Context) (map[int64]string, error) {
	out := make(map[int64]string)
	for id, r := range f.runs {
		if r.sessionID == nil {
			out[id] = r.sessionToken
		}
	}
	return out, nil
}

// BindSession binds every unbound run sharing sessionToken, like the store's
// single UPDATE.
func (f *fakeSessionTokenStore) BindSession(_ context.Context, sessionToken string, sessionID string) (int64, error) {
	var bound int64
	for _, r := range f.runs {
		if r.sessionToken != sessionToken || r.sessionID != nil {
			continue
		}
		sid := sessionID
		r.sessionID = &sid
		bound++
	}
	return bound, nil
}

func (f *fakeSessionTokenStore) WindowsForSession(_ context.Context, sessionID string) ([]harvest.Window, error) {
	var out []harvest.Window
	for id, r := range f.runs {
		if r.sessionID != nil && *r.sessionID == sessionID {
			out = append(out, harvest.Window{StageRunID: id, SessionID: sessionID, StartedAt: r.startedAt})
		}
	}
	return out, nil
}

var (
	_ harvest.SessionTokenBinder = (*fakeSessionTokenStore)(nil)
	_ harvest.WindowSource       = (*fakeSessionTokenStore)(nil)
)

func newStoreWatcher(dir string, store *fakeSessionTokenStore) (*harvest.Watcher, *fakeHarvestSink) {
	sink := newFakeHarvestSink()
	return harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(store), sessionBinderDeps{binder: store}, nil), sink
}

func sessionOf(store *fakeSessionTokenStore, id int64) string {
	if r := store.runs[id].sessionID; r != nil {
		return *r
	}
	return ""
}

// Two transcripts are discovered in the opposite order of the tokens they
// belong to; binding by the token each carries (not by discovery order) and
// attributing the next cycle's usage proves neither run gets the other's.
func TestCrossedSessionTokensBindEachRunToItsOwnSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	store := &fakeSessionTokenStore{runs: map[int64]*crossedTokenRun{
		1: {sessionToken: "mf-session-token-alpha", startedAt: started},
		2: {sessionToken: "mf-session-token-beta", startedAt: started},
	}}
	alpha, beta := filepath.Join(dir, "b-session-alpha.jsonl"), filepath.Join(dir, "a-session-beta.jsonl")
	writeFile(t, alpha, transcriptLine("session-alpha", 0, "flow stage begin -stage do.tests -session-token mf-session-token-alpha -harness claude-code"))
	writeFile(t, beta, transcriptLine("session-beta", 0, "flow stage begin -stage do.tests -session-token mf-session-token-beta -harness claude-code"))
	w, sink := newStoreWatcher(dir, store)

	runOnce(t, w)
	if sessionOf(store, 1) != "session-alpha" || sessionOf(store, 2) != "session-beta" {
		t.Fatalf("sessions = %q, %q, want session-alpha, session-beta", sessionOf(store, 1), sessionOf(store, 2))
	}
	appendFile(t, alpha, transcriptLine("session-alpha", 111, ""))
	appendFile(t, beta, transcriptLine("session-beta", 222, ""))
	runOnce(t, w)
	if got1, got2 := sink.totals[1].Main.Input, sink.totals[2].Main.Input; got1 != 111 || got2 != 222 {
		t.Errorf("main input = %d and %d, want 111 and 222 (each run's own session)", got1, got2)
	}
}

// countingSessionTokenBinder is a single-run SessionTokenBinder fake for the
// resolution lifecycle tests (bounded give-up, ambiguity, already-bound).
type countingSessionTokenBinder struct {
	sessionToken string
	stageRunID   int64
	bound        map[int64]string
	bindCalls    int

	// giveUpState reproduces RecordSessionTokenGiveUp's upsert: retries
	// start at 0 on a token's first recording and rise by one per later
	// one; a test seeds it to simulate a give-up persisted by a prior
	// process. giveUpCalls snapshots the state after each call.
	giveUpState map[string]*harvest.GiveUp
	giveUpCalls []harvest.GiveUp

	// seededGiveUps is what PersistedGiveUps returns.
	seededGiveUps         []harvest.GiveUp
	persistedGiveUpsCalls int

	// unattributedTokenErr is returned by every MarkDispatchesUnattributed.
	unattributedTokenCalls []unattributedTokenCall
	unattributedTokenErr   error
}

// unattributedTokenCall is one MarkDispatchesUnattributed (token form) call.
type unattributedTokenCall struct {
	token      string
	reason     string
	candidates int
}

func (c *countingSessionTokenBinder) UnresolvedSessionTokens(_ context.Context) (map[int64]string, error) {
	if _, ok := c.bound[c.stageRunID]; ok {
		return map[int64]string{}, nil
	}
	return map[int64]string{c.stageRunID: c.sessionToken}, nil
}

func (c *countingSessionTokenBinder) BindSession(_ context.Context, sessionToken string, sessionID string) (int64, error) {
	c.bindCalls++
	if sessionToken != c.sessionToken {
		return 0, fmt.Errorf("counting session token binder: unknown token %q", sessionToken)
	}
	if c.bound == nil {
		c.bound = map[int64]string{}
	}
	if _, already := c.bound[c.stageRunID]; already {
		return 0, nil
	}
	c.bound[c.stageRunID] = sessionID
	return 1, nil
}

func (c *countingSessionTokenBinder) RecordSessionTokenGiveUp(_ context.Context, token, reason string, _ time.Time) error {
	if c.giveUpState == nil {
		c.giveUpState = map[string]*harvest.GiveUp{}
	}
	g, ok := c.giveUpState[token]
	if !ok {
		g = &harvest.GiveUp{Token: token}
		c.giveUpState[token] = g
	} else {
		g.Retries++
	}
	g.Reason = reason
	c.giveUpCalls = append(c.giveUpCalls, *g)
	return nil
}

func (c *countingSessionTokenBinder) PersistedGiveUps(_ context.Context) ([]harvest.GiveUp, error) {
	c.persistedGiveUpsCalls++
	return c.seededGiveUps, nil
}

func (c *countingSessionTokenBinder) MarkDispatchesUnattributed(_ context.Context, token, reason string, candidates int) error {
	c.unattributedTokenCalls = append(c.unattributedTokenCalls, unattributedTokenCall{token: token, reason: reason, candidates: candidates})
	return c.unattributedTokenErr
}

var _ harvest.SessionTokenBinder = (*countingSessionTokenBinder)(nil)

func binderWatcher(dir string, binder harvest.SessionTokenBinder, logger *slog.Logger) *harvest.Watcher {
	return harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(),
		harvest.NewAttributor(&fakeWindowSource{bySession: map[string][]harvest.Window{}}), sessionBinderDeps{binder: binder}, logger)
}

func markLine(session, token string) string {
	return transcriptLine(session, 0, "flow stage begin -session-token "+token)
}

// A token appearing several cycles after the mark, inside the bound, binds.
func TestSessionTokenResolvesOnALaterCycleWithinTheBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binder := &countingSessionTokenBinder{sessionToken: "mf-later-cycle", stageRunID: 42}
	w := binderWatcher(dir, binder, nil)
	for range 3 {
		runOnce(t, w)
	}
	if binder.bindCalls != 0 {
		t.Fatalf("bindCalls = %d before the token appears, want 0", binder.bindCalls)
	}
	writeFile(t, filepath.Join(dir, "late.jsonl"), markLine("session-late", "mf-later-cycle"))
	runOnce(t, w)
	if binder.bindCalls != 1 || binder.bound[42] != "session-late" {
		t.Fatalf("bindCalls = %d, bound = %q, want 1 and session-late", binder.bindCalls, binder.bound[42])
	}
}

// A token found in two sessions is never bound and reported once, not every cycle.
func TestSessionTokenMatchedByTwoSessionsRecordsNoSessionAndStopsRetrying(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binder := &countingSessionTokenBinder{sessionToken: "mf-ambiguous", stageRunID: 7}
	writeFile(t, filepath.Join(dir, "one.jsonl"), markLine("session-one", "mf-ambiguous"))
	writeFile(t, filepath.Join(dir, "two.jsonl"), markLine("session-two", "mf-ambiguous"))
	var logBuf bytes.Buffer
	w := binderWatcher(dir, binder, slog.New(slog.NewTextHandler(&logBuf, nil)))

	runOnce(t, w)
	if binder.bindCalls != 0 || !strings.Contains(logBuf.String(), "more than one session") {
		t.Fatalf("bindCalls = %d, log = %q, want 0 binds and the ambiguity reported", binder.bindCalls, logBuf.String())
	}
	logBuf.Reset()
	runOnce(t, w)
	if binder.bindCalls != 0 || logBuf.Len() != 0 {
		t.Fatalf("second cycle: bindCalls = %d, log = %q, want 0 and silence", binder.bindCalls, logBuf.String())
	}
}

// A token whose transcript never appears is abandoned after 60 cycles,
// logged once, and not resolved even if its line shows up afterward.
func TestSessionTokenStopsBeingScannedAfterBoundedGiveUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binder := &countingSessionTokenBinder{sessionToken: "mf-never-appears", stageRunID: 99}
	var logBuf bytes.Buffer
	w := binderWatcher(dir, binder, slog.New(slog.NewTextHandler(&logBuf, nil)))
	for range 60 {
		runOnce(t, w)
	}
	if got := strings.Count(logBuf.String(), "giving up"); got != 1 {
		t.Fatalf("give-up logged %d times after 60 cycles, want 1: %q", got, logBuf.String())
	}
	writeFile(t, filepath.Join(dir, "toolate.jsonl"), markLine("session-toolate", "mf-never-appears"))
	logBuf.Reset()
	runOnce(t, w)
	if binder.bindCalls != 0 || strings.Contains(logBuf.String(), "giving up") {
		t.Fatalf("bindCalls = %d, log = %q, want no binding and no second give-up", binder.bindCalls, logBuf.String())
	}
}

// A run the binder no longer reports as unresolved is never handed to
// BindSession again, even with a transcript carrying its token to read.
func TestAlreadyBoundRunIsNeverReconsidered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binder := &countingSessionTokenBinder{sessionToken: "mf-already-bound", stageRunID: 5, bound: map[int64]string{5: "session-original"}}
	writeFile(t, filepath.Join(dir, "session.jsonl"), markLine("session-imposter", "mf-already-bound"))
	runOnce(t, binderWatcher(dir, binder, nil))
	if binder.bindCalls != 0 || binder.bound[5] != "session-original" {
		t.Fatalf("bindCalls = %d, bound = %q, want 0 and session-original", binder.bindCalls, binder.bound[5])
	}
}

// The mark and the same turn's own usage arrive in one batch: binding must
// not lose that batch (the offset would move past it for good).
func TestBindMarkAndFirstUsageInSameBatchAreBothAttributed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := &fakeSessionTokenStore{runs: map[int64]*crossedTokenRun{
		1: {sessionToken: "mf-same-batch", startedAt: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)},
	}}
	writeFile(t, filepath.Join(dir, "session.jsonl"),
		transcriptLine("session-same-batch", 5, "flow stage begin -session-token mf-same-batch")+transcriptLine("session-same-batch", 333, ""))
	w, sink := newStoreWatcher(dir, store)
	runOnce(t, w)
	if got := sessionOf(store, 1); got != "session-same-batch" {
		t.Fatalf("session after cycle 1 = %q, want session-same-batch", got)
	}
	runOnce(t, w)
	if got := sink.totals[1].Main.Input; got != 338 {
		t.Errorf("tokens.main.input = %d, want 338 (the mark's own turn plus the second message, neither lost)", got)
	}
}

// A run created with an already-bound token never enters the unresolved set,
// so its batch commits in the same cycle instead of being withheld.
func TestSecondMarkOfAnAlreadyBoundTokenCommitsInTheSameCycle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	bound := "session-shared"
	// Run 1's window opens an hour later, so only run 2's is open for the message.
	store := &fakeSessionTokenStore{runs: map[int64]*crossedTokenRun{
		1: {sessionToken: "mf-shared", sessionID: &bound, startedAt: started.Add(time.Hour)},
		2: {sessionToken: "mf-shared", sessionID: &bound, startedAt: started},
	}}
	writeFile(t, filepath.Join(dir, "session.jsonl"), transcriptLine("session-shared", 77, "flow stage begin -session-token mf-shared"))
	w, sink := newStoreWatcher(dir, store)
	if touched := runOnce(t, w); touched != 1 || sink.totals[2].Main.Input != 77 {
		t.Fatalf("touched %d, run 2 main input %d, want 1 and 77 committed in the same cycle", touched, sink.totals[2].Main.Input)
	}
}

// togglableSessionTokenBinder is a single-run binder whose run can be
// reported not-pending, to model a token that only becomes pending after its
// own mark bytes were already read past.
type togglableSessionTokenBinder struct {
	noopGiveUpRecorder
	sessionToken string
	stageRunID   int64
	pending      bool
	bound        map[int64]string
	boundOrder   []string
	bindCalls    int
}

func (b *togglableSessionTokenBinder) UnresolvedSessionTokens(_ context.Context) (map[int64]string, error) {
	if _, bound := b.bound[b.stageRunID]; !b.pending || bound {
		return map[int64]string{}, nil
	}
	return map[int64]string{b.stageRunID: b.sessionToken}, nil
}

func (b *togglableSessionTokenBinder) BindSession(_ context.Context, sessionToken string, sessionID string) (int64, error) {
	b.bindCalls++
	if sessionToken != b.sessionToken {
		return 0, fmt.Errorf("togglable session token binder: unknown token %q", sessionToken)
	}
	if b.bound == nil {
		b.bound = map[int64]string{}
	}
	b.bound[b.stageRunID] = sessionID
	b.boundOrder = append(b.boundOrder, sessionID)
	return 1, nil
}

var _ harvest.SessionTokenBinder = (*togglableSessionTokenBinder)(nil)

// A session that only mentions A's token (a grep) must not receive A's run
// once the token becomes pending after A's real mark was read past.
func TestMentionAfterOwnMarkIsConsumedDoesNotMisattribute(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	token := "mf-k172-silent-misattribution"
	binder := &togglableSessionTokenBinder{sessionToken: token, stageRunID: 202}
	w := binderWatcher(dir, binder, nil)

	writeFile(t, filepath.Join(dir, "session-a.jsonl"), markLine("session-a", token))
	runOnce(t, w)
	binder.pending = true
	writeFile(t, filepath.Join(dir, "session-b.jsonl"), transcriptLine("session-b", 0, "grep '"+token+"' /tmp/dispatch.log"))
	runOnce(t, w)
	if binder.bindCalls != 0 || len(binder.boundOrder) != 0 {
		t.Fatalf("bindCalls = %d, bound to %v, want no binding: session-b only mentioned the token", binder.bindCalls, binder.boundOrder)
	}
}

// runMarkCommand runs one cycle over a one-file transcript carrying a single
// Bash tool_use command and returns the binder.
func runMarkCommand(t *testing.T, token string, stageRunID int64, sessionID, command string) *togglableSessionTokenBinder {
	t.Helper()
	dir := t.TempDir()
	binder := &togglableSessionTokenBinder{sessionToken: token, stageRunID: stageRunID, pending: true}
	writeFile(t, filepath.Join(dir, "session.jsonl"), transcriptLine(sessionID, 0, command))
	runOnce(t, binderWatcher(dir, binder, nil))
	return binder
}

// A mark binds wherever it sits in the command (the invocation, not its
// position, is what counts); a command that only carries the token as data
// never binds, while an echoed mark-shaped example is an accepted residual
// false positive (an anchor would re-reject real multi-line marks).
func TestMarkRecognitionByInvocationNotPosition(t *testing.T) {
	t.Parallel()
	const begin = "flow stage begin -stage do.tests -session-token TOKEN -harness claude-code"
	for _, tc := range []struct {
		name, command string
		binds         bool
	}{
		{"bare invocation", begin, true},
		{"behind cd &&", "cd /repo && " + begin, true},
		{"after variable assignments and a cd, same line", "N=kan; T=mf-x; cd /repo && " + begin, true},
		{"on a later line after assignments and a bare cd", "N=kan; T=mf-x; cd /repo\n" + begin, true},
		{"on a later line of a multi-statement block", "WT=/repo\ncd \"$WT\"\n" + begin, true},
		{"flags reordered", "cd /repo && flow stage begin -harness claude-code -stage do.tests -session-token TOKEN change-name", true},
		{"token quoted", `flow stage begin -stage do.tests -session-token 'TOKEN' -harness claude-code`, true},
		{"-session-token=value form", "flow stage begin -stage do.tests -session-token=TOKEN -harness claude-code", true},
		{"-session-token=value form, quoted", `flow stage begin -stage do.tests -session-token="TOKEN" -harness claude-code`, true},
		{"line-continuation form", "flow stage begin -command '/flow' \\\n  -stage do.workspace-export \\\n  -harness claude-code \\\n  -session-token TOKEN \\\n  change-name", true},
		{"echoed mark-shaped example", `echo "` + begin + `"`, true},
		{"grep for the token", "grep 'TOKEN' ~/.claude/projects/*/*.jsonl", false},
		{"psql query naming the token", `psql -U flow -d flow -tAc "SELECT id FROM stage_runs WHERE session_token='TOKEN'"`, false},
		{"piped cat", "cat /tmp/dispatch.log | grep TOKEN", false},
		{"bare mention", "echo TOKEN", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := "mf-k174-" + strings.NewReplacer(" ", "-", ",", "", "=", "-", "'", "").Replace(tc.name)
			binder := runMarkCommand(t, token, 7, "session-shape", strings.ReplaceAll(tc.command, "TOKEN", token))
			if tc.binds != (binder.bindCalls == 1) || (tc.binds && binder.bound[7] != "session-shape") {
				t.Errorf("bindCalls = %d, bound = %q, want binds=%v", binder.bindCalls, binder.bound[7], tc.binds)
			}
		})
	}
}

// fakeDispatchMetricsSink records every merge call's raw patch.
type fakeDispatchMetricsSink struct {
	merged  map[int64]int // dispatchID -> call count
	patches map[int64][]json.RawMessage
}

func (s *fakeDispatchMetricsSink) MergeDispatchMetrics(_ context.Context, dispatchID int64, patch json.RawMessage) error {
	if s.merged == nil {
		s.merged = map[int64]int{}
	}
	s.merged[dispatchID]++
	if s.patches == nil {
		s.patches = map[int64][]json.RawMessage{}
	}
	s.patches[dispatchID] = append(s.patches[dispatchID], patch)
	return nil
}

var _ harvest.DispatchMetricsSink = (*fakeDispatchMetricsSink)(nil)

// TestGiveUpIsPersisted is task 5 steps 1 and 2 (tasks.md): both of
// resolveSessionTokens' give-up branches -- case 0, the bounded window
// exhausted, and the default branch, the token matched more than one
// session -- must persist the give-up through the binder before this
// Watcher's own in-memory gaveUpTokens set stops it searching, and each
// branch's reason must be its own, not a shared string reused for both
// (design.md's "say plainly where cost could not be attributed" needs the
// two failures told apart, not merged into one).
func TestGiveUpIsPersisted(t *testing.T) {
	t.Parallel()
	var exhaustedReason, ambiguousReason string

	t.Run("bounded window exhausted", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-never-appears-persisted"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 501}
		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

		// 60 empty cycles: nothing to find, so the give-up bound
		// (maxSessionTokenResolutionCycles, watcher.go) is reached on the
		// last of these -- the same drive
		// TestSessionTokenStopsBeingScannedAfterBoundedGiveUp already
		// uses for the in-memory-only half of this behaviour.
		for i := range 60 {
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce (cycle %d): %v", i, err)
			}
		}

		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times after the bounded window, want exactly 1: %v", len(binder.giveUpCalls), binder.giveUpCalls)
		}
		if got := binder.giveUpCalls[0].Token; got != token {
			t.Fatalf("persisted give-up token = %q, want %q", got, token)
		}
		exhaustedReason = binder.giveUpCalls[0].Reason
		if exhaustedReason == "" {
			t.Fatalf("persisted give-up reason is empty, want a reason naming the bounded window")
		}

		// One more cycle must not persist the give-up again: the
		// in-memory gaveUpTokens set is what stops this same process
		// re-searching within one run (task 6 step 2, tasks.md); the
		// store is only what survives the process, not what is
		// re-written every idle cycle after.
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce (extra cycle): %v", err)
		}
		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times after an extra cycle, want still 1", len(binder.giveUpCalls))
		}
	})

	t.Run("ambiguous", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-ambiguous-persisted"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 502}

		writeMark := func(name, sessionID string) {
			line := fmt.Sprintf(`{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":%q,"message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token `+token+`"}}]}}`+"\n", sessionID)
			if err := os.WriteFile(filepath.Join(dir, name), []byte(line), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		writeMark("one.jsonl", "session-one")
		writeMark("two.jsonl", "session-two")

		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}

		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times for the ambiguous token, want exactly 1: %v", len(binder.giveUpCalls), binder.giveUpCalls)
		}
		if got := binder.giveUpCalls[0].Token; got != token {
			t.Fatalf("persisted give-up token = %q, want %q", got, token)
		}
		ambiguousReason = binder.giveUpCalls[0].Reason
		if ambiguousReason == "" {
			t.Fatalf("persisted give-up reason is empty, want a reason naming the ambiguity")
		}
	})

	if exhaustedReason != "" && ambiguousReason != "" && exhaustedReason == ambiguousReason {
		t.Fatalf("both give-up reasons are %q -- the exhausted-window and ambiguous-match cases must persist distinct reasons, not a shared one", exhaustedReason)
	}
}

// TestGiveUpStampsItsOwnDispatches is task 6.1 (tasks.md, "Stamp a
// given-up session's own dispatches"): task 6 wired the give-up itself
// into RecordSessionTokenGiveUp, but left nothing stamping the
// dispatches of a session that gave up -- the "cost unattributed --
// session never bound" state task 8 renders had no producer at all.
func TestGiveUpStampsItsOwnDispatches(t *testing.T) {
	t.Parallel()
	t.Run("bounded window exhausted", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-never-appears-stamped"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 801}
		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

		for i := range 60 {
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce (cycle %d): %v", i, err)
			}
		}

		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times, want exactly 1: %v", len(binder.giveUpCalls), binder.giveUpCalls)
		}
		if len(binder.unattributedTokenCalls) != 1 {
			t.Fatalf("MarkDispatchesUnattributed called %d times, want exactly 1: %v", len(binder.unattributedTokenCalls), binder.unattributedTokenCalls)
		}
		got := binder.unattributedTokenCalls[0]
		if got.token != token {
			t.Fatalf("stamped token = %q, want %q", got.token, token)
		}
		if got.reason != binder.giveUpCalls[0].Reason {
			t.Fatalf("stamped reason = %q, want %q (the same reason the give-up itself recorded)", got.reason, binder.giveUpCalls[0].Reason)
		}
	})

	t.Run("ambiguous", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-ambiguous-stamped"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 802}

		writeMark := func(name, sessionID string) {
			line := fmt.Sprintf(`{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":%q,"message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token `+token+`"}}]}}`+"\n", sessionID)
			if err := os.WriteFile(filepath.Join(dir, name), []byte(line), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		writeMark("one.jsonl", "session-one")
		writeMark("two.jsonl", "session-two")

		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}

		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times, want exactly 1: %v", len(binder.giveUpCalls), binder.giveUpCalls)
		}
		if len(binder.unattributedTokenCalls) != 1 {
			t.Fatalf("MarkDispatchesUnattributed called %d times, want exactly 1: %v", len(binder.unattributedTokenCalls), binder.unattributedTokenCalls)
		}
		got := binder.unattributedTokenCalls[0]
		if got.token != token {
			t.Fatalf("stamped token = %q, want %q", got.token, token)
		}
		if got.reason != binder.giveUpCalls[0].Reason {
			t.Fatalf("stamped reason = %q, want %q (the same reason the give-up itself recorded)", got.reason, binder.giveUpCalls[0].Reason)
		}
		if got.candidates != 2 {
			t.Fatalf("stamped candidates = %d, want 2 (the two sessions this token matched)", got.candidates)
		}
	})

	t.Run("stamp failure never blocks the give-up", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-stamp-fails"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 803}
		binder.unattributedTokenErr = errors.New("stamp store outage")
		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, logger)

		for i := range 60 {
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce (cycle %d): %v", i, err)
			}
		}

		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times despite the stamp erroring, want exactly 1: a stamp failure must never block the give-up itself from being recorded: %v", len(binder.giveUpCalls), binder.giveUpCalls)
		}
		if len(binder.unattributedTokenCalls) != 1 {
			t.Fatalf("MarkDispatchesUnattributed called %d times, want exactly 1 even though it errored", len(binder.unattributedTokenCalls))
		}
		if !strings.Contains(logBuf.String(), "stamp unattributed dispatches failed") || !strings.Contains(logBuf.String(), "stamp store outage") {
			t.Fatalf("log output = %q, want it to report both the stamp failure and the injected error: a stamp failure that is silently dropped is not \"never blocks\" -- the run continuing is only half of that guarantee, the failure being visible is the other half", logBuf.String())
		}

		// The give-up stands even though its stamp failed: one more cycle
		// must not re-record either call -- w.gaveUpTokens still stops
		// this process re-searching a token it has already given up on,
		// stamp error or not.
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce (extra cycle): %v", err)
		}
		if len(binder.giveUpCalls) != 1 {
			t.Fatalf("RecordSessionTokenGiveUp called %d times after an extra cycle, want still 1", len(binder.giveUpCalls))
		}
		if len(binder.unattributedTokenCalls) != 1 {
			t.Fatalf("MarkDispatchesUnattributed called %d times after an extra cycle, want still 1", len(binder.unattributedTokenCalls))
		}
	})
}

// TestPersistedGiveUpBindsFromAFullyConsumedTranscript is task 6.2
// (tasks.md, "bind a retried token by scanning, not by waiting for new
// bytes") -- the gap task 12's own live restart measured, which none of
// task 5's or task 6's own tests caught because their fake binder and
// fresh sink both start every transcript at offset 0: the real defect
// only shows once a transcript's harvest_offsets already sits at that
// file's own EOF -- kan-302's own measured state -- *before* the token
// that transcript's mark carries is retried. matchSessionTokens
// (watcher.go) only ever scans bytes newly read this cycle, so nothing
// in the ordinary path can find a mark sitting behind an offset that will
// never move again.
//
// Every subtest here pre-seeds the fake sink's own offset for a
// transcript to that file's exact size (os.Stat), reproducing "already
// fully consumed" directly rather than driving 60+ real RunOnce cycles
// to get there.
func TestPersistedGiveUpBindsFromAFullyConsumedTranscript(t *testing.T) {
	t.Parallel()
	t.Run("binds", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-consumed-retry"
		const stageRunID = int64(901)
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: stageRunID}
		binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}

		path := filepath.Join(dir, "consumed.jsonl")
		// The mark and this same line's own usage arrive together, the
		// ordinary shape Claude Code flushes a turn in (RunOnce's own doc
		// comment, "withholding a batch that revealed a sessionToken") --
		// carrying real usage here, alongside a real open window for the
		// session this mark identifies, is what makes the property-1
		// assertions below meaningful: a wrongly-attributing scan would
		// have somewhere to attribute these 1000+500 tokens to, not merely
		// nowhere to put them.
		line := `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-consumed","message":{"model":"claude-opus-5","usage":{"input_tokens":1000,"output_tokens":500},"content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token ` + token + `"}}]}}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}

		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{
			"session-consumed": {{
				StageRunID: stageRunID,
				SessionID:  "session-consumed",
				StartedAt:  time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC),
			}},
		}}
		sink := newFakeHarvestSink()
		// Simulate a prior process having already fully harvested this
		// transcript, before this token's give-up was ever persisted:
		// harvest_offsets for path is already at EOF.
		sink.offsets[path] = info.Size()

		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}

		if binder.persistedGiveUpsCalls != 1 {
			t.Fatalf("PersistedGiveUps called %d times, want exactly 1", binder.persistedGiveUpsCalls)
		}
		if binder.bindCalls != 1 {
			t.Fatalf("bindCalls = %d, want 1: a persisted give-up whose mark sits behind the harvest offset must still bind", binder.bindCalls)
		}
		if binder.bound[stageRunID] != "session-consumed" {
			t.Fatalf("bound session for stage run %d = %q, want session-consumed", stageRunID, binder.bound[stageRunID])
		}

		// Property 1 ("never re-attribute usage"): the scan must produce
		// no usage records and must not move harvest_offsets. commitCount
		// staying 0 proves CommitHarvestBatch was never called at all --
		// stronger than checking totals, which could stay zero merely
		// because nothing happened to be wired up to receive them.
		if sink.commitCount != 0 {
			t.Fatalf("commitCount = %d, want 0: binding a retried token must never attribute or commit this transcript's usage a second time", sink.commitCount)
		}
		gotOffset, found, err := sink.GetHarvestOffset(context.Background(), path)
		if err != nil {
			t.Fatalf("GetHarvestOffset: %v", err)
		}
		if !found || gotOffset != info.Size() {
			t.Fatalf("harvest offset for %s = (%d, %v), want (%d, true) unchanged", path, gotOffset, found, info.Size())
		}
		if _, ok := sink.totals[stageRunID]; ok {
			t.Fatalf("stage run %d has a committed token total, want none: this transcript's usage must never be attributed by this scan", stageRunID)
		}
	})

	t.Run("ambiguous still refuses", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-consumed-ambiguous"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 902}
		binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}

		writeConsumed := func(name, sessionID string) string {
			line := fmt.Sprintf(`{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":%q,"message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token `+token+`"}}]}}`+"\n", sessionID)
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
			return p
		}
		one := writeConsumed("one.jsonl", "session-one")
		two := writeConsumed("two.jsonl", "session-two")

		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		for _, p := range []string{one, two} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			sink.offsets[p] = info.Size() // both already fully consumed
		}

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, logger)

		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}

		if binder.bindCalls != 0 {
			t.Fatalf("bindCalls = %d, want 0: a retried token whose marks sit in two already-consumed transcripts must still refuse to bind", binder.bindCalls)
		}
		if !strings.Contains(logBuf.String(), "more than one session") {
			t.Fatalf("log output = %q, want a message reporting the ambiguity", logBuf.String())
		}
	})

	t.Run("mention only never binds even behind the offset", func(t *testing.T) {
		dir := t.TempDir()
		const token = "mf-consumed-mention-only"
		binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 903}
		binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}

		path := filepath.Join(dir, "mentioned.jsonl")
		line := `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-mentioning","message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"grep '` + token + `' /tmp/dispatch.log"}}]}}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}

		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		sink := newFakeHarvestSink()
		sink.offsets[path] = info.Size() // already consumed, like the real mark's own transcript would be

		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if binder.bindCalls != 0 {
			t.Fatalf("bindCalls = %d, want 0: a command that only mentions the token, even behind the offset, must never bind it (KAN-172 F4)", binder.bindCalls)
		}
	})
}

// TestPersistedGiveUpIsRetriedOnStart is task 5 step 3 (tasks.md), the
// kan-302 recovery case: a token a prior process gave up on, whose
// binder now reports it through PersistedGiveUps, must be searched for
// again once a fresh Watcher's first cycle reads that persisted state --
// and, its transcript now carrying the mark, must bind.
func TestPersistedGiveUpIsRetriedOnStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const token = "mf-recovered"
	binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 601}
	binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}

	path := filepath.Join(dir, "recovered.jsonl")
	line := `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-recovered","message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token ` + token + `"}}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}

	windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if binder.persistedGiveUpsCalls != 1 {
		t.Fatalf("PersistedGiveUps called %d times, want exactly 1: a fresh Watcher must read the persisted give-ups at start so this token re-enters the pending set instead of relying on an empty in-memory map by accident", binder.persistedGiveUpsCalls)
	}
	if binder.bindCalls != 1 {
		t.Fatalf("bindCalls = %d, want 1: the persisted give-up's token must be searched for again now that its mark exists", binder.bindCalls)
	}
	if binder.bound[601] != "session-recovered" {
		t.Fatalf("bound session for stage run 601 = %q, want session-recovered", binder.bound[601])
	}
}

// TestRetryStillBounded is task 5 step 4 (tasks.md): a token retried
// after a restart, whose transcript still carries no mark, must give up
// again after the same bounded window as the first attempt -- not loop
// forever now that it has already been retried once -- and that second
// give-up's retries figure must rise from whatever the persisted state
// already recorded.
func TestRetryStillBounded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const token = "mf-retried-and-still-missing"
	binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 701}
	binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}
	// giveUpState is seeded to match seededGiveUps: this token has
	// already been recorded twice before this test's own retry (retries:
	// 1 -- store.Store.RecordSessionTokenGiveUp's own doc comment,
	// giveups.go, "retries starts at 0 on the first recording"), so the
	// retry this test drives is its third recording and must land at
	// retries: 2.
	binder.giveUpState = map[string]*harvest.GiveUp{
		token: {Token: token, Reason: "session-never-bound", Retries: 1},
	}

	windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)

	// A fresh bounded window, exactly as long as the first attempt's own
	// (task 6 step 3, tasks.md, "w.tokenCycles starts fresh") --
	// maxSessionTokenResolutionCycles, 60 (watcher.go). Checkpointing one
	// cycle short of the bound, before driving the final cycle, pins the
	// window's actual *length* rather than only its upper bound: an
	// implementation that seeded a retried token's own cycle counter from
	// somewhere other than zero -- from the persisted retries figure, say
	// -- could give up well before cycle 60 and still pass a check that
	// only asserted "has given up by cycle 60".
	for i := range 59 {
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce (cycle %d): %v", i, err)
		}
	}
	if binder.persistedGiveUpsCalls != 1 {
		t.Fatalf("PersistedGiveUps called %d times, want exactly 1 (at start): a token retried across a restart must still be searched for on one fresh bounded window, not re-read on every cycle", binder.persistedGiveUpsCalls)
	}
	if len(binder.giveUpCalls) != 0 {
		t.Fatalf("RecordSessionTokenGiveUp called %d times after 59 of the retry's 60 cycles, want 0: the retry's bounded window must be exactly as long as the first attempt's, not shorter", len(binder.giveUpCalls))
	}

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (cycle 60): %v", err)
	}
	if len(binder.giveUpCalls) != 1 {
		t.Fatalf("RecordSessionTokenGiveUp called %d times after the retry's own bounded window, want exactly 1: %v", len(binder.giveUpCalls), binder.giveUpCalls)
	}
	if got := binder.giveUpCalls[0].Retries; got != 2 {
		t.Fatalf("retry's give-up retries = %d, want 2: this is the token's third recording, and retries rises by one on every recording after the first (giveups.go)", got)
	}

	// The retry is itself bounded exactly as the first attempt was: one
	// more cycle beyond this second window must not persist a third
	// give-up.
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (extra cycle): %v", err)
	}
	if len(binder.giveUpCalls) != 1 {
		t.Fatalf("RecordSessionTokenGiveUp called %d times after an extra cycle, want still 1", len(binder.giveUpCalls))
	}
}

// TestWatcherMergesApportionedDispatchMetrics drives the KAN-414 behaviour
// through a real Watcher: where the dispatch-grain second pass's
// bestDispatchWindow (attribute.go) cannot attribute a record to one
// dispatch -- two windows sharing the record's agent id -- the watcher no
// longer stamps the candidates unattributed (the discard path this
// change removes); it merges each candidate its pro-rata share of the
// record's usage instead, with the concurrency-attribution record riding
// the same patch. A clean record in the same batch still attributes
// outright, exactly as it always did.
func TestWatcherMergesApportionedDispatchMetrics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binder := &countingSessionTokenBinder{}

	dispatchWindows := &fakeDispatchWindowSource{bySession: map[string][]harvest.DispatchWindow{
		mainSessionID: {
			panelWindow(t, 1, "agent-one", "2026-01-01T00:10:00Z"),
			panelWindow(t, 2, "agent-one", "2026-01-01T00:10:00.5Z"),
		},
	}}
	dispatchSink := &fakeDispatchMetricsSink{}

	ambiguousLine := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:10:30Z","sessionId":%q,"isSidechain":true,"agentId":"agent-one","message":{"model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":1}}}`+"\n", mainSessionID)
	cleanLine := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:10:00.2Z","sessionId":%q,"isSidechain":true,"message":{"model":"claude-opus-5","usage":{"input_tokens":99,"output_tokens":7}}}`+"\n", mainSessionID)
	if err := os.WriteFile(filepath.Join(dir, "panel.jsonl"), []byte(ambiguousLine+cleanLine), 0o644); err != nil {
		t.Fatalf("write panel.jsonl: %v", err)
	}

	stageWindows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(stageWindows), sessionBinderAndDispatchDeps{
		sessionBinderDeps: sessionBinderDeps{binder: binder},
		windows:           dispatchWindows,
		sink:              dispatchSink,
	}, nil)

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if dispatchSink.merged[1] != 1 || dispatchSink.merged[2] != 1 {
		t.Fatalf("merges = %v, want one patch per candidate dispatch", dispatchSink.merged)
	}
	if len(binder.unattributedTokenCalls) != 0 {
		t.Fatalf("token-form stamps = %v, want none -- the ambiguity is apportioned now, not given up", binder.unattributedTokenCalls)
	}

	var patch1, patch2 harvest.MetricsPatch
	if err := json.Unmarshal(dispatchSink.patches[1][0], &patch1); err != nil {
		t.Fatalf("unmarshal dispatch 1 patch: %v", err)
	}
	if err := json.Unmarshal(dispatchSink.patches[2][0], &patch2); err != nil {
		t.Fatalf("unmarshal dispatch 2 patch: %v", err)
	}
	if got := patch1.Tokens.Sidechain.Input; got != 102 {
		t.Errorf("dispatch 1 sidechain input = %d, want 102 (the clean record's 99 plus its 3/5 share)", got)
	}
	if patch1.Apportioned == nil || patch1.Apportioned.Records != 1 {
		t.Errorf("dispatch 1 apportioned = %+v, want one apportioned record share", patch1.Apportioned)
	}
	if got := patch2.Tokens.Sidechain.Input; got != 2 {
		t.Errorf("dispatch 2 sidechain input = %d, want 2 (its 2/5 share)", got)
	}
	if patch2.Apportioned == nil || patch2.Apportioned.Records != 1 {
		t.Errorf("dispatch 2 apportioned = %+v, want one apportioned record share", patch2.Apportioned)
	}
}

// TestRunOnceIteratesAllSources pins the kan-479 watcher-shape change: a
// Watcher holds a list of transcript sources, and one RunOnce pass scans
// every source's root -- a transcript under each of two roots is read and
// committed in the same pass.
func TestRunOnceIteratesAllSources(t *testing.T) {
	t.Parallel()
	dirA := t.TempDir()
	dirB := t.TempDir()

	line := `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-a","message":{"model":"claude-opus-5","usage":{"input_tokens":3,"output_tokens":1}}}` + "\n"
	claudePath := filepath.Join(dirA, "session.jsonl")
	otherPath := filepath.Join(dirB, "session.jsonl")
	for _, p := range []string{claudePath, otherPath} {
		if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	sink := newFakeHarvestSink()
	// A source-less attributor: both files carry usage that belongs to no
	// window in this test -- the assertion is on discovery and commit, not
	// attribution -- so the windows source answers empty for every session.
	w := harvest.NewWatcher([]harvest.Source{
		harvest.NewClaudeSource(dirA),
		harvest.NewClaudeSource(dirB),
	}, sink, harvest.NewAttributor(&fakeWindowSource{bySession: map[string][]harvest.Window{}}), harvest.NoDeps{}, nil)

	touched, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if touched != 2 {
		t.Fatalf("RunOnce touched %d files, want 2 (one per source)", touched)
	}
	for _, p := range []string{claudePath, otherPath} {
		offset, found, err := sink.GetHarvestOffset(context.Background(), p)
		if err != nil || !found || offset == 0 {
			t.Errorf("harvest offset for %s = (%d, %v, %v), want a committed non-zero offset", p, offset, found, err)
		}
	}
}

// newRetriedScanCounter builds a Watcher over one transcript that carries no
// mark for a persisted give-up's token, so the token stays pending on every
// cycle, and counts the Claude source's ReadAllCmds calls. firstErr, when
// non-nil, is what the first call returns instead of reading.
func newRetriedScanCounter(t *testing.T, firstErr func(path string) error) (*harvest.Watcher, *int) {
	t.Helper()
	dir := t.TempDir()
	const token = "mf-scan-once"
	binder := &countingSessionTokenBinder{sessionToken: token, stageRunID: 811}
	binder.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}
	path := filepath.Join(dir, "unrelated.jsonl")
	line := `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-other","message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"echo nothing to see"}}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	src := harvest.NewClaudeSource(dir)
	inner := src.ReadAllCmds
	reads := 0
	src.ReadAllCmds = func(p string) ([]harvest.CommandRecord, error) {
		reads++
		if reads == 1 && firstErr != nil {
			return nil, firstErr(p)
		}
		return inner(p)
	}
	windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
	w := harvest.NewWatcher([]harvest.Source{src}, newFakeHarvestSink(), harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)
	return w, &reads
}

func runCycles(t *testing.T, w *harvest.Watcher, n int) {
	t.Helper()
	for i := range n {
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce (cycle %d): %v", i, err)
		}
	}
}

func TestRetriedTokenScanReadsEachTranscriptOnce(t *testing.T) {
	t.Parallel()
	w, reads := newRetriedScanCounter(t, nil)
	runCycles(t, w, 5)
	if *reads != 1 {
		t.Fatalf("ReadAllCmds called %d times over 5 cycles, want 1: bytes behind a committed offset never change, so one whole-file pass per process is enough", *reads)
	}
}

func TestRetriedTokenScanRerunsAfterReadError(t *testing.T) {
	t.Parallel()
	t.Run("transient error reruns", func(t *testing.T) {
		w, reads := newRetriedScanCounter(t, func(string) error { return errors.New("transient") })
		runCycles(t, w, 3)
		if *reads != 2 {
			t.Fatalf("ReadAllCmds called %d times over 3 cycles, want 2: a pass with a transient read failure is not done, so the next cycle runs it again", *reads)
		}
	})
	t.Run("vanished file counts as scanned", func(t *testing.T) {
		w, reads := newRetriedScanCounter(t, func(p string) error { return fmt.Errorf("harvest: open %s: %w", p, fs.ErrNotExist) })
		runCycles(t, w, 3)
		if *reads != 1 {
			t.Fatalf("ReadAllCmds called %d times over 3 cycles, want 1: a file gone from disk has no marks left to find, so it must not keep the scan alive", *reads)
		}
	})
}

// flakyStoreBinder fails its first bindFails BindSession calls and its first
// giveUpFails RecordSessionTokenGiveUp calls with a transient error -- the
// "will retry" branches resolveSessionTokens logs and continues past.
type flakyStoreBinder struct {
	*countingSessionTokenBinder
	bindFails, giveUpFails int
}

func (f *flakyStoreBinder) BindSession(ctx context.Context, token, sessionID string) (int64, error) {
	if f.bindFails > 0 {
		f.bindFails--
		return 0, errors.New("transient store error")
	}
	return f.countingSessionTokenBinder.BindSession(ctx, token, sessionID)
}

func (f *flakyStoreBinder) RecordSessionTokenGiveUp(ctx context.Context, token, reason string, at time.Time) error {
	if f.giveUpFails > 0 {
		f.giveUpFails--
		return errors.New("transient store error")
	}
	return f.countingSessionTokenBinder.RecordSessionTokenGiveUp(ctx, token, reason, at)
}

// TestRetriedTokenScanRerunsAfterFailedResolve pins that the once-per-process
// scan counts as done only once its matches were acted on: a store failure
// while binding or refusing a retried token must not leave the token to be
// retried from an empty match set, since its marks sit in bytes only the
// scan reads.
func TestRetriedTokenScanRerunsAfterFailedResolve(t *testing.T) {
	t.Parallel()
	const token = "mf-flaky-resolve"
	markLine := func(sessionID string) string {
		return `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"` + sessionID + `","message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"flow stage begin -session-token ` + token + `"}}]}}` + "\n"
	}
	newWatcher := func(t *testing.T, binder *flakyStoreBinder, sessions ...string) *harvest.Watcher {
		t.Helper()
		dir := t.TempDir()
		sink := newFakeHarvestSink()
		for _, sessionID := range sessions {
			path := filepath.Join(dir, sessionID+".jsonl")
			line := markLine(sessionID)
			if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			sink.offsets[path] = int64(len(line)) // already fully harvested
		}
		windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
		return harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), sessionBinderDeps{binder: binder}, nil)
	}
	newBinder := func() *countingSessionTokenBinder {
		b := &countingSessionTokenBinder{sessionToken: token, stageRunID: 77}
		b.seededGiveUps = []harvest.GiveUp{{Token: token, Reason: "session-never-bound", Retries: 1}}
		return b
	}

	t.Run("failed bind is retried from the scan", func(t *testing.T) {
		inner := newBinder()
		w := newWatcher(t, &flakyStoreBinder{countingSessionTokenBinder: inner, bindFails: 1}, "session-x")
		runCycles(t, w, 3)
		if inner.bound[77] != "session-x" {
			t.Fatalf("bound = %v, want stage run 77 bound to session-x: a transient BindSession failure must be retried with the scan's match", inner.bound)
		}
	})
	t.Run("failed ambiguity give-up is retried as ambiguous", func(t *testing.T) {
		inner := newBinder()
		w := newWatcher(t, &flakyStoreBinder{countingSessionTokenBinder: inner, giveUpFails: 1}, "session-x", "session-y")
		runCycles(t, w, 3)
		if len(inner.giveUpCalls) != 1 || inner.giveUpCalls[0].Reason != "matched more than one session" {
			t.Fatalf("give-up calls = %+v, want one recorded as ambiguous: a failed give-up record must be retried with the scan's two matches", inner.giveUpCalls)
		}
	})
}

func TestManyPendingTokensEachBindToTheirOwnMark(t *testing.T) {
	t.Parallel()
	pending := make(map[int64]string, 200)
	for i := range 200 {
		pending[int64(i)] = fmt.Sprintf("mf-t%d", i)
	}
	commands := []harvest.CommandRecord{
		{SessionID: "s-a", Command: "flow stage begin -session-token mf-t7"},
		{SessionID: "s-b", Command: "flow stage end --session-token='mf-t42'"},
		{SessionID: "s-c", Command: "flow stage mark -session-token=mf-t42 x"},
		{SessionID: "s-d", Command: "grep mf-t9 log.txt"},
		{SessionID: "s-e", Command: "echo -session-token mf-t11"},
	}
	matched := map[string]map[string]bool{}
	w := harvest.NewWatcher(nil, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), harvest.NoDeps{}, nil)

	if !harvest.MatchSessionTokensForTest(w, pending, commands, matched) {
		t.Fatal("matchSessionTokens = false, want true: two pending tokens carry a mark")
	}
	want := map[string]map[string]bool{
		"mf-t7":  {"s-a": true},
		"mf-t42": {"s-b": true, "s-c": true},
	}
	if fmt.Sprint(matched) != fmt.Sprint(want) {
		t.Fatalf("matched = %v, want %v: a mention or a command with no mark verb must bind nothing", matched, want)
	}
}

// lookupCountingSink counts GetHarvestOffset calls per path, so a test can
// tell a skipped transcript from one the watcher looked up again.
type lookupCountingSink struct {
	*fakeHarvestSink
	lookups map[string]int
}

func (s *lookupCountingSink) GetHarvestOffset(ctx context.Context, path string) (int64, bool, error) {
	s.lookups[path]++
	return s.fakeHarvestSink.GetHarvestOffset(ctx, path)
}

const unchangedTranscriptLine = `{"type":"assistant","timestamp":"2025-12-01T00:00:01Z","sessionId":"session-other","message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"echo nothing to see"}}]}}` + "\n"

func newLookupCountingWatcher(t *testing.T) (*harvest.Watcher, *lookupCountingSink, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(path, []byte(unchangedTranscriptLine), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	sink := &lookupCountingSink{fakeHarvestSink: newFakeHarvestSink(), lookups: map[string]int{}}
	windows := &fakeWindowSource{bySession: map[string][]harvest.Window{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), harvest.NoDeps{}, nil)
	return w, sink, path
}

func TestUnchangedTranscriptSkipsOffsetLookup(t *testing.T) {
	t.Parallel()
	w, sink, path := newLookupCountingWatcher(t)
	runCycles(t, w, 1)
	if sink.lookups[path] != 1 {
		t.Fatalf("lookups after cycle 1 = %d, want 1", sink.lookups[path])
	}
	runCycles(t, w, 2)
	if sink.lookups[path] != 1 {
		t.Fatalf("lookups after cycle 3 = %d, want 1: a transcript whose size equals the offset this watcher last committed has nothing new to read", sink.lookups[path])
	}
}

func TestGrownTranscriptIsReadAfterSkip(t *testing.T) {
	t.Parallel()
	w, sink, path := newLookupCountingWatcher(t)
	runCycles(t, w, 2)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := f.WriteString(unchangedTranscriptLine); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
	runCycles(t, w, 1)
	if sink.lookups[path] != 2 {
		t.Fatalf("lookups after growth = %d, want 2: a grown transcript must be read", sink.lookups[path])
	}
	if want := int64(2 * len(unchangedTranscriptLine)); sink.offsets[path] != want {
		t.Fatalf("committed offset = %d, want %d: the appended line must be harvested", sink.offsets[path], want)
	}

	if err := os.Truncate(path, int64(len(unchangedTranscriptLine))); err != nil {
		t.Fatalf("truncate %s: %v", path, err)
	}
	runCycles(t, w, 1)
	if sink.lookups[path] != 3 {
		t.Fatalf("lookups after truncation = %d, want 3: a truncated transcript is read, never skipped", sink.lookups[path])
	}
}

// stampRecordingDeps satisfies harvest.Deps by recording every
// StampDispatchAgent call, leaving every other method as NoDeps' no-op --
// sessionBinderDeps' own shape, applied to the KAN-322 stamper.
type stampRecordingDeps struct {
	harvest.NoDeps

	stamps     []stampCall
	loopStamps []stampCall
}

func (d *stampRecordingDeps) StampLoopDispatchAgent(ctx context.Context, key, agentID string) (bool, error) {
	d.loopStamps = append(d.loopStamps, stampCall{"", key, agentID})
	return true, nil
}

type stampCall struct {
	sessionToken string
	key          string
	agentID      string
}

func (d *stampRecordingDeps) StampDispatchAgent(ctx context.Context, sessionToken, key, agentID string) (bool, error) {
	d.stamps = append(d.stamps, stampCall{sessionToken, key, agentID})
	return true, nil
}

// stampFixtureLines builds a transcript's lines: one per argument, joined
// newline-terminated, so a test can state begin/launch lines and read
// their pairing off the result.
func stampFixtureLines(lines ...string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

// stampBeginCommand is the begin invocation's own text, kept separate
// from the line fixture so tests that build a transcript line around a
// MODIFIED command marshal the command text, never the whole line.
const stampBeginCommand = "flow record dispatch begin -change kan-322 -role implementer -key task-1-implementer -session-token mf-kan322 -started-at 2026-01-01T00:00:00Z"

const stampBeginLine = `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":"` + stampBeginCommand + `"}}]}}`

const stampLaunchLine = `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a68cee7239419a7e7"}}`

// TestWatcherStampsLaunchAgainstPrecedingBegin is KAN-322's watcher-level
// wiring check: a begin command and the launch result that follows it, in
// one batch, stamp the launch's agent id onto the row the begin named --
// through deps' DispatchAgentStamper, once the batch has actually
// committed.
func TestWatcherStampsLaunchAgainstPrecedingBegin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, stampFixtureLines(stampBeginLine, stampLaunchLine), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if len(deps.stamps) != 1 {
		t.Fatalf("got %d stamps, want 1: %+v", len(deps.stamps), deps.stamps)
	}
	want := stampCall{"mf-kan322", "task-1-implementer", "a68cee7239419a7e7"}
	if deps.stamps[0] != want {
		t.Errorf("stamp = %+v, want %+v", deps.stamps[0], want)
	}
}

// keyStampDeps answers StampSessionDispatchAgent true for the keys it
// holds and records every keyed and time-paired stamp.
type keyStampDeps struct {
	harvest.NoDeps

	rows  map[string]bool
	keyed []stampCall
	timed []stampCall
}

func (d *keyStampDeps) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (bool, error) {
	if !d.rows[key] {
		return false, nil
	}
	d.keyed = append(d.keyed, stampCall{sessionID, key, agentID})
	return true, nil
}

func (d *keyStampDeps) StampDispatchAgent(ctx context.Context, sessionToken, key, agentID string) (bool, error) {
	d.timed = append(d.timed, stampCall{sessionToken, key, agentID})
	return true, nil
}

// TestWatcherStampsALaunchByItsDescriptionKey pins kan-1000 round 9: the
// begins went out in slot order, the launches verifier first, and time
// pairing rotated every row by one. A launch whose description's first word
// names its row stamps that row, and the begins it used claim nothing later.
func TestWatcherStampsALaunchByItsDescriptionKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	keys := []string{"panel-9-primary+principles", "panel-9-test-sanity+performance", "visual-verify-fixrun1-final-gymie"}
	var cmd []string
	for _, k := range keys {
		cmd = append(cmd, "flow record dispatch begin -change kan-1000 -role reviewer -key "+k+" -session-token mf-k1000f1")
	}
	command, err := json.Marshal(strings.Join(cmd, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	begin := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(command) + `}}]}}`
	launch := func(at, desc, agent string) string {
		return `{"type":"user","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `","description":"` + desc + `"}}`
	}
	if err := os.WriteFile(path, stampFixtureLines(begin,
		launch("00:00:20", keys[2], "av"),
		launch("00:00:23", keys[0], "ap"),
		launch("00:00:26", keys[1], "at"),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &keyStampDeps{rows: map[string]bool{keys[0]: true, keys[1]: true, keys[2]: true}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	want := []stampCall{{"s", keys[2], "av"}, {"s", keys[0], "ap"}, {"s", keys[1], "at"}}
	if !reflect.DeepEqual(deps.keyed, want) {
		t.Errorf("keyed stamps = %+v, want %+v", deps.keyed, want)
	}
	if len(deps.timed) != 0 {
		t.Fatalf("time pairing stamped: %+v", deps.timed)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(launch("00:00:41", "Task 1/1 (x)", "ai") + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	if len(deps.timed) != 0 {
		t.Errorf("a begin a keyed stamp used claimed a later launch: %+v", deps.timed)
	}
}

// TestWatcherStampsATaskDescribedLaunchByItsPrefix pins kan-1023's row
// 7560: a launch described "Task 13/13 (...)" stamps by the prefix
// "task-13-" instead of the key "Task", and two denied Agent calls nearer
// its begin never pair the begin by time.
func TestWatcherStampsATaskDescribedLaunchByItsPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc, key, prefix string
	}{
		{"Task 13/13 (visual-verify fixes)", "task-13-implementer", "task-13-"},
		{"Tasks 2+3+5+8/12 (review)", "task-2+3+5+8-reviewer", "task-2+3+5+8-"},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.jsonl")
			command, err := json.Marshal("flow record dispatch begin -change kan-1023 -role implementer -key " + tc.key + " -session-token mf-k1023")
			if err != nil {
				t.Fatal(err)
			}
			begin := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(command) + `}}]}}`
			agentCall := func(at, id string) string {
				return `{"type":"assistant","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","id":"` + id + `","name":"Agent","input":{"prompt":"p"}}]}}`
			}
			denial := func(at, id string) string {
				return `{"type":"user","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"PreToolUse:Agent hook error: Dispatch blocked"}]},"toolUseResult":"Error: PreToolUse:Agent hook error: Dispatch blocked"}`
			}
			launch := `{"type":"user","timestamp":"2026-01-01T00:01:25Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"afd","description":"` + tc.desc + `"}}`
			if err := os.WriteFile(path, stampFixtureLines(begin,
				agentCall("00:00:31", "u1"), denial("00:00:32", "u1"),
				agentCall("00:00:58", "u2"), denial("00:00:59", "u2"),
				agentCall("00:01:24", "u3"), launch,
			), 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			deps := &keyStampDeps{rows: map[string]bool{tc.prefix: true}}
			w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
			if want := []stampCall{{"s", tc.prefix, "afd"}}; !reflect.DeepEqual(deps.keyed, want) {
				t.Errorf("keyed stamps = %+v, want %+v", deps.keyed, want)
			}
			if len(deps.timed) != 0 {
				t.Errorf("time pairing stamped: %+v", deps.timed)
			}
		})
	}
}

// rowStampDeps stamps, keyed or by time, only a row its rows map holds --
// the store's answer before and after the begin command has run.
type rowStampDeps struct {
	harvest.NoDeps

	rows    map[string]bool
	stamped []stampCall
}

func (d *rowStampDeps) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (bool, error) {
	if !d.rows[key] {
		return false, nil
	}
	d.stamped = append(d.stamped, stampCall{sessionID, key, agentID})
	delete(d.rows, key)
	return true, nil
}

func (d *rowStampDeps) StampDispatchAgent(ctx context.Context, sessionToken, key, agentID string) (bool, error) {
	return d.StampSessionDispatchAgent(ctx, sessionToken, key, agentID)
}

// TestWatcherRetriesAPairWhoseRowIsNotWrittenYet replays kan-1010's panel
// round 0: two launches, then the Bash call recording both begins, read in
// one batch before that call had written the rows. The pairs stamp in the
// next batch, once the rows exist, instead of being spent on rows not there.
func TestWatcherRetriesAPairWhoseRowIsNotWrittenYet(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	keys := []string{"panel-0-primary+principles", "panel-0-test-sanity+performance"}
	command, err := json.Marshal("N=kan-1010; flow record dispatch begin -change $N -role reviewer -key " + keys[0] +
		" -session-token mf-k1010b; flow record dispatch begin -change $N -role reviewer -key " + keys[1] + " -session-token mf-k1010b")
	if err != nil {
		t.Fatal(err)
	}
	launch := func(at, desc, agent string) string {
		return `{"type":"user","timestamp":"2026-10-21T` + at + `Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `","description":"` + desc + `"}}`
	}
	begin := `{"type":"assistant","timestamp":"2026-10-21T20:22:13Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(command) + `}}]}}`
	if err := os.WriteFile(path, stampFixtureLines(
		launch("20:22:05", keys[0]+" review", "a198d990a8e9305e5"),
		launch("20:22:07", keys[1]+" review", "ad9089f7f5a39abe2"),
		begin,
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &rowStampDeps{rows: map[string]bool{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(deps.stamped) != 0 {
		t.Fatalf("stamped before the rows existed: %+v", deps.stamped)
	}

	deps.rows = map[string]bool{keys[0]: true, keys[1]: true}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	// The session's next Bash call, nine minutes on: any later batch with an
	// event of its own retries the pending pairs.
	if _, err := f.WriteString(`{"type":"assistant","timestamp":"2026-10-21T20:31:05Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":"git status"}}]}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	want := []stampCall{{"s", keys[0], "a198d990a8e9305e5"}, {"s", keys[1], "ad9089f7f5a39abe2"}}
	if !reflect.DeepEqual(deps.stamped, want) {
		t.Errorf("stamps = %+v, want %+v", deps.stamped, want)
	}
}

// TestWatcherNeverPairsARowlessBeginWithALaterLaunch pins Task 9's Review
// Focus: a begin whose row never appears stays pending, and a later round's
// begin and launch stamp only the later round's own row.
func TestWatcherNeverPairsARowlessBeginWithALaterLaunch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	launch := func(at, desc, agent string) string {
		return `{"type":"user","timestamp":"2026-10-21T` + at + `Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `","description":"` + desc + `"}}`
	}
	begin := func(at, key string) string {
		command, err := json.Marshal("flow record dispatch begin -change kan-1010 -role reviewer -key " + key + " -session-token mf-k1010b")
		if err != nil {
			t.Fatal(err)
		}
		return `{"type":"assistant","timestamp":"2026-10-21T` + at + `Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(command) + `}}]}}`
	}
	if err := os.WriteFile(path, stampFixtureLines(
		launch("20:22:05", "round one", "agent-one"),
		begin("20:22:13", "panel-0-ghost"),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &rowStampDeps{rows: map[string]bool{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	deps.rows = map[string]bool{"panel-1-primary": true}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(launch("20:23:01", "round two", "agent-two") + "\n" + begin("20:23:09", "panel-1-primary") + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	want := []stampCall{{"mf-k1010b", "panel-1-primary", "agent-two"}}
	if !reflect.DeepEqual(deps.stamped, want) {
		t.Errorf("stamps = %+v, want %+v", deps.stamped, want)
	}
}

// TestWatcherDropsALateBeginAKeyedStampUsed pins the per-path memory of
// keyed stamps: a launch stamped by its description key in one batch, whose
// begin is only read in a later batch, leaves that begin unable to claim a
// following unkeyed launch by time.
func TestWatcherDropsALateBeginAKeyedStampUsed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	key := "panel-9-primary+principles"
	launch := func(at, desc, agent string) string {
		return `{"type":"user","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `","description":"` + desc + `"}}`
	}
	if err := os.WriteFile(path, stampFixtureLines(launch("00:00:20", key, "ap")), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &keyStampDeps{rows: map[string]bool{key: true}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if want := []stampCall{{"s", key, "ap"}}; !reflect.DeepEqual(deps.keyed, want) {
		t.Fatalf("keyed stamps = %+v, want %+v", deps.keyed, want)
	}

	command, err := json.Marshal("flow record dispatch begin -change kan-1000 -role reviewer -key " + key + " -session-token mf-k1000f1")
	if err != nil {
		t.Fatal(err)
	}
	begin := `{"type":"assistant","timestamp":"2026-01-01T00:00:30Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(command) + `}}]}}`
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(begin + "\n" + launch("00:00:41", "Task 1/1 (x)", "ai") + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	if len(deps.timed) != 0 {
		t.Errorf("a late begin a keyed stamp used claimed a later launch: %+v", deps.timed)
	}
}

// TestWatcherStampsLoopLaunchByItsKey pins KAN-967: a fix-loop launch,
// whose begin the PreToolUse hook recorded and no transcript command
// carries, stamps the row its prompt's Key line names -- and never pairs
// with a begin that happens to sit in reach, which belongs to another
// dispatch.
func TestWatcherStampsLoopLaunchByItsKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	loopLaunch := `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"aloop1","prompt":"Before anything else, read the baseline.\n\nKey: self-review-kan-1-plan\n\nPlan it."}}`
	if err := os.WriteFile(path, stampFixtureLines(stampBeginLine, loopLaunch), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	want := []stampCall{{"", "self-review-kan-1-plan", "aloop1"}}
	if !reflect.DeepEqual(deps.loopStamps, want) {
		t.Errorf("loop stamps = %+v, want %+v", deps.loopStamps, want)
	}
	if len(deps.stamps) != 0 {
		t.Errorf("the loop launch paired with a begin: %+v", deps.stamps)
	}
}

// TestWatcherCarriesBeginAcrossBatchBoundary pins the cross-batch case:
// the begin commits in one batch and the launch lands in bytes the next
// RunOnce reads, so the pairing must survive between cycles -- one begin
// per path carried forward, exactly as the watcher's own pending lists'
// states.
func TestWatcherCarriesBeginAcrossBatchBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, stampFixtureLines(stampBeginLine), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (begin batch): %v", err)
	}
	if len(deps.stamps) != 0 {
		t.Fatalf("got %d stamps before the launch existed, want 0", len(deps.stamps))
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open for append: %v", err)
	}
	if _, err := f.WriteString(stampLaunchLine + "\n"); err != nil {
		t.Fatalf("append launch: %v", err)
	}
	f.Close()

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (launch batch): %v", err)
	}
	if len(deps.stamps) != 1 {
		t.Fatalf("got %d stamps after the launch landed, want 1", len(deps.stamps))
	}
	want := stampCall{"mf-kan322", "task-1-implementer", "a68cee7239419a7e7"}
	if deps.stamps[0] != want {
		t.Errorf("stamp = %+v, want %+v", deps.stamps[0], want)
	}
}

// TestWatcherLeavesLaunchWithoutBeginUnstamped is the silence case: a
// launch whose transcript holds no begin command before it stamps
// nothing -- there is no row to name, and guessing one would be exactly
// the misattribution the pairing exists to avoid.
func TestWatcherLeavesLaunchWithoutBeginUnstamped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, stampFixtureLines(stampLaunchLine), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(deps.stamps) != 0 {
		t.Errorf("got %d stamps, want 0: %+v", len(deps.stamps), deps.stamps)
	}
}

// TestWatcherPairsPanelRoundBeginsRecordedAfterTheLaunches is the review
// panel's own ordering: a round's dispatches all launch in one message --
// two launch results, seconds apart -- and their begins are recorded in
// one Bash call afterwards (review-panel.md), each begin's -started-at
// naming its own launch. Line order would give the first launch whatever
// begin precedes it; time-nearest pairing gives each launch the begin
// that names it, which is the whole point of stamping panel slots.
func TestWatcherPairsPanelRoundBeginsRecordedAfterTheLaunches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	launch2 := strings.Replace(stampLaunchLine, "a68cee7239419a7e7", "a8884ead3c626d980", 1)
	launch2 = strings.Replace(launch2, "00:00:01Z", "00:00:02Z", 1)
	begin2 := strings.Replace(stampBeginLine, "task-1-implementer", "task-2-reviewer", 1)
	begin2 = strings.Replace(begin2, "mf-kan322", "mf-kan322-b", 1)
	begin2 = strings.Replace(begin2, "-started-at 2026-01-01T00:00:00Z", "-started-at 2026-01-01T00:00:02Z", 1)
	// One Bash call, both begins: line-continuation wrapped, joined with
	// && -- the shape review-panel.md's own templates produce.
	combined := "flow record dispatch begin -change kan-322 -role reviewer -key task-1-implementer \\\n" +
		"  -session-token mf-kan322 -started-at 2026-01-01T00:00:00Z && \\\n" +
		"flow record dispatch begin -change kan-322 -role reviewer -key task-2-reviewer \\\n" +
		"  -session-token mf-kan322-b -started-at 2026-01-01T00:00:02Z"
	if err := os.WriteFile(path, stampFixtureLines(stampLaunchLine, launch2), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (launch batch): %v", err)
	}
	if len(deps.stamps) != 0 {
		t.Fatalf("got %d stamps before the begins landed, want 0", len(deps.stamps))
	}

	commandJSON, err := json.Marshal(combined)
	if err != nil {
		t.Fatalf("marshal command: %v", err)
	}
	appendLine(t, path, `{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(commandJSON)+`}}]}}`)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (begin batch): %v", err)
	}

	if len(deps.stamps) != 2 {
		t.Fatalf("got %d stamps, want 2: %+v", len(deps.stamps), deps.stamps)
	}
	// Nearest-first claims the zero-delta pair before the one-second
	// pair, so the call order is pairing-order, not slot order: compare
	// as a set.
	want := map[stampCall]bool{
		{"mf-kan322", "task-1-implementer", "a68cee7239419a7e7"}: true,
		{"mf-kan322-b", "task-2-reviewer", "a8884ead3c626d980"}:  true,
	}
	for _, got := range deps.stamps {
		if !want[got] {
			t.Errorf("unexpected stamp %+v", got)
		}
		delete(want, got)
	}
	for wnt := range want {
		t.Errorf("missing stamp %+v", wnt)
	}
}

// appendLine appends one newline-terminated transcript line to an
// existing fixture file, so a test can grow it between RunOnce calls.
func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open for append: %v", err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestWatcherReadsPanelRoundBeginsScript pins kan-1026's self-review I2: a
// round's begins recorded by panel-round-begins.sh run inside flow-guard, so
// the transcript holds only the script's invocation. The watcher reads it as
// one begin per slot, key panel-<round>-<slot>, token its fourth argument,
// and both launches stamp a slot row.
func TestWatcherReadsPanelRoundBeginsScript(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	launch2 := strings.Replace(stampLaunchLine, "a68cee7239419a7e7", "a8884ead3c626d980", 1)
	launch2 = strings.Replace(launch2, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(path, stampFixtureLines(stampLaunchLine, launch2), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (launch batch): %v", err)
	}

	commandJSON, err := json.Marshal("/a/skills/flow/scripts/panel-round-begins.sh /wt kan-322 4 mf-kan322 primary:opus:high principles:opus:high:origin/main")
	if err != nil {
		t.Fatalf("marshal command: %v", err)
	}
	appendLine(t, path, `{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(commandJSON)+`}}]}}`)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (begin batch): %v", err)
	}

	keys, agents := map[string]bool{}, map[string]bool{}
	for _, got := range deps.stamps {
		if got.sessionToken != "mf-kan322" {
			t.Errorf("stamp %+v, want token mf-kan322", got)
		}
		keys[got.key], agents[got.agentID] = true, true
	}
	if len(deps.stamps) != 2 || !keys["panel-4-primary"] || !keys["panel-4-principles"] ||
		!agents["a68cee7239419a7e7"] || !agents["a8884ead3c626d980"] {
		t.Fatalf("stamps = %+v, want panel-4-primary and panel-4-principles on the two launches", deps.stamps)
	}
}

// TestWatcherDeniedBeginNeverClaimsLaterLaunch is the fix the panel's
// stale-begin finding demanded: a begin whose dispatch was denied -- an
// errored Agent tool result -- is retired, never left pending, so it
// cannot claim a later launch across a batch boundary before the
// launch's true begin arrives. The later launch waits and pairs with the
// begin that actually names it.
func TestWatcherDeniedBeginNeverClaimsLaterLaunch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	agentUse := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","id":"uA","name":"Agent","input":{}}]}}`
	denied := `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","message":{"content":[{"type":"tool_result","tool_use_id":"uA","is_error":true,"content":"PreToolUse hook denied the Agent call"}]}}`
	if err := os.WriteFile(path, stampFixtureLines(stampBeginLine, agentUse, denied), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	deps := &stampRecordingDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (denied batch): %v", err)
	}
	if len(deps.stamps) != 0 {
		t.Fatalf("got %d stamps in the denied batch, want 0", len(deps.stamps))
	}

	// Batch 2: a panel round's launch, 59s after the denial -- inside the
	// tolerance the retired begin would have abused.
	launch := strings.Replace(stampLaunchLine, "00:00:01Z", "00:01:00Z", 1)
	appendLine(t, path, launch)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (launch batch): %v", err)
	}
	if len(deps.stamps) != 0 {
		t.Fatalf("got %d stamps, want 0 -- the denied begin must not claim this launch: %+v", len(deps.stamps), deps.stamps)
	}

	// Batch 3: the launch's true begin, recorded after the launches as a
	// panel round records them; the carried launch pairs with it.
	begin2 := strings.Replace(stampBeginCommand, "task-1-implementer", "task-2-reviewer", 1)
	begin2 = strings.Replace(begin2, "mf-kan322", "mf-kan322-b", 1)
	begin2 = strings.Replace(begin2, "-started-at 2026-01-01T00:00:00Z", "-started-at 2026-01-01T00:01:00Z", 1)
	commandJSON, err := json.Marshal(begin2)
	if err != nil {
		t.Fatalf("marshal begin: %v", err)
	}
	appendLine(t, path, `{"type":"assistant","timestamp":"2026-01-01T00:01:01Z","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(commandJSON)+`}}]}}`)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (begin batch): %v", err)
	}

	want := []stampCall{{"mf-kan322-b", "task-2-reviewer", "a68cee7239419a7e7"}}
	if len(deps.stamps) != 1 || deps.stamps[0] != want[0] {
		t.Errorf("stamps = %+v, want %+v", deps.stamps, want)
	}
}

// TestWatcherMatchesStageMark pins that a `flow stage mark` invocation
// binds its -session-token exactly as `stage begin` does: /flow-fast marks
// its empty stages with it, and where CLAUDE_CODE_SESSION_ID is unset the
// token search is the only thing that attributes those runs to a session.
func TestWatcherMatchesStageMark(t *testing.T) {
	t.Parallel()
	const token = "ff-kan860-stage-mark"
	command := "flow stage mark -command '/flow-fast' -stages flow.preflight,flow.unfinished-work-gate -harness claude-code -session-token " + token + " kan-860"
	binder := runMarkCommand(t, token, 860, "session-stage-mark", command)
	if binder.bindCalls != 1 {
		t.Fatalf("bindCalls = %d, want 1: a `stage mark` must bind its token like `stage begin`", binder.bindCalls)
	}
	if binder.bound[860] != "session-stage-mark" {
		t.Fatalf("bound session = %q, want session-stage-mark", binder.bound[860])
	}
}

// TestWatcherStampsKan964BeginShapes replays the four begin shapes kan-964's
// dispatcher actually wrote, each of which left rows unmeasured or stamped
// another dispatch's id onto them: begins chained with `;` behind an end,
// a session token passed through a shell variable, same-instant begins
// whose key order differs from their text order, and an inline begin that
// must not claim a launch it will never own.
func TestWatcherStampsKan964BeginShapes(t *testing.T) {
	t.Parallel()
	bash := func(ts, command string) string {
		c, err := json.Marshal(command)
		if err != nil {
			t.Fatalf("marshal command: %v", err)
		}
		return `{"type":"assistant","timestamp":"` + ts + `","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	launch := func(ts, agentID string) string {
		return `{"type":"user","timestamp":"` + ts + `","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agentID + `"}}`
	}
	const begin = "flow record dispatch begin -change c -role reviewer -model opus"
	cases := []struct {
		name  string
		lines []string
		want  []stampCall
	}{
		{
			name: "begin chained behind an end with ;",
			lines: []string{
				bash("2026-01-01T00:00:00Z", "flow record dispatch end -change c -key task-1-implementer -session-token mf-t -outcome completed; "+begin+" -key task-1-reviewer -session-token mf-t"),
				launch("2026-01-01T00:00:10Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-1-reviewer", "a1"}},
		},
		{
			name: "session token through a shell variable",
			lines: []string{
				launch("2026-01-01T00:00:00Z", "a1"),
				bash("2026-01-01T00:00:03Z", "N=c; T=mf-t\n"+begin+" -key task-8-implementer -session-token $T"),
			},
			want: []stampCall{{"mf-t", "task-8-implementer", "a1"}},
		},
		{
			name: "backtick substitution is not a literal session token",
			lines: []string{
				launch("2026-01-01T00:00:00Z", "a1"),
				bash("2026-01-01T00:00:03Z", "T=`pwd`; "+begin+" -key task-9-bad -session-token $T"),
				bash("2026-01-01T00:00:04Z", begin+" -key task-9-good -session-token mf-t"),
			},
			want: []stampCall{{"mf-t", "task-9-good", "a1"}},
		},
		{
			name: "same-instant begins pair in text order, not key order",
			lines: []string{
				launch("2026-01-01T00:00:00Z", "a-impl"),
				launch("2026-01-01T00:00:00Z", "a-review"),
				bash("2026-01-01T00:00:03Z", begin+" -key task-5-implementer -session-token mf-t\n"+begin+" -key task-1+2-reviewer -session-token mf-t"),
			},
			want: []stampCall{{"mf-t", "task-5-implementer", "a-impl"}, {"mf-t", "task-1+2-reviewer", "a-review"}},
		},
		{
			name: "inline begin leaves the launch to its own begin",
			lines: []string{
				bash("2026-01-01T00:00:00Z", begin+" -key task-13-reviewer -session-token mf-t"),
				bash("2026-01-01T00:00:55Z", begin+" -agent-id inline -key task-13-implementer-fix-3 -session-token mf-t"),
				launch("2026-01-01T00:01:00Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-13-reviewer", "a1"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.jsonl")
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			deps := &stampRecordingDeps{}
			w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
			// One line per cycle, the way a live watcher meets them.
			for _, line := range tc.lines {
				appendLine(t, path, line)
				if _, err := w.RunOnce(context.Background()); err != nil {
					t.Fatalf("RunOnce: %v", err)
				}
			}
			if len(deps.stamps) != len(tc.want) {
				t.Fatalf("got stamps %+v, want %+v", deps.stamps, tc.want)
			}
			for i := range tc.want {
				if deps.stamps[i] != tc.want[i] {
					t.Errorf("stamp %d = %+v, want %+v", i, deps.stamps[i], tc.want[i])
				}
			}
		})
	}
}

// TestWatcherStampsKan925LoopBegins replays the begin shapes kan-916's
// dispatcher actually wrote: begins recorded inside shell `for` loops -- a
// loop variable in `-key`, or whole flag bundles behind `eval $var` -- to
// keep one Bash call per wave. The loop text names no literal row, so the
// old parser yielded no begin at all (or a template key matching nothing)
// and every one of those launches stayed pending until evicted: 7 of
// kan-916's 20 launched dispatches kept an empty agent_id. Expanding the
// loop over its literal words recovers one literal begin per iteration,
// and a key or token still carrying an unresolvable `$` names no row and
// claims no launch.
func TestWatcherStampsKan925LoopBegins(t *testing.T) {
	t.Parallel()
	bash := func(ts, command string) string {
		c, err := json.Marshal(command)
		if err != nil {
			t.Fatalf("marshal command: %v", err)
		}
		return `{"type":"assistant","timestamp":"` + ts + `","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	launch := func(ts, agentID string) string {
		return `{"type":"user","timestamp":"` + ts + `","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agentID + `"}}`
	}
	const begin = "flow record dispatch begin -change c -role implementer -model opus"
	cases := []struct {
		name  string
		lines []string
		want  []stampCall
	}{
		{
			name: "for loop over literal keys stamps each launch in order",
			lines: []string{
				bash("2026-01-01T00:00:00Z", `for g in 1 2 3; do `+begin+` -effort $([ $g = 3 ] && echo high || echo medium) -key group-$g-implementer -session-token mf-t; done`),
				launch("2026-01-01T00:01:37.027Z", "a1"),
				launch("2026-01-01T00:01:37.032Z", "a2"),
				launch("2026-01-01T00:01:37.037Z", "a3"),
			},
			want: []stampCall{{"mf-t", "group-1-implementer", "a1"}, {"mf-t", "group-2-implementer", "a2"}, {"mf-t", "group-3-implementer", "a3"}},
		},
		{
			name: "for loop over quoted flag bundles through eval stamps each launch",
			lines: []string{
				bash("2026-01-01T00:00:00Z", `for a in "-role implementer -model opus -effort medium -key group-5-implementer" "-role reviewer -model opus -effort high -key task-4+5+6-reviewer"; do eval flow record dispatch begin -change c $a -session-token mf-t; done`),
				launch("2026-01-01T00:01:23.408Z", "a1"),
				launch("2026-01-01T00:01:23.460Z", "a2"),
			},
			want: []stampCall{{"mf-t", "group-5-implementer", "a1"}, {"mf-t", "task-4+5+6-reviewer", "a2"}},
		},
		{
			name: "unresolvable template key claims no launch",
			lines: []string{
				bash("2026-01-01T00:00:00Z", begin+` -key task-9-good -session-token mf-t`),
				bash("2026-01-01T00:00:58Z", begin+` -key group-$g-implementer -session-token mf-t`),
				launch("2026-01-01T00:01:00Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-9-good", "a1"}},
		},
		{
			name: "command substitution holding && does not shred the begin",
			lines: []string{
				bash("2026-01-01T00:00:00Z", begin+` -effort $([ 1 = 1 ] && echo high || echo medium) -key task-7-implementer -session-token mf-t`),
				launch("2026-01-01T00:00:20Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-7-implementer", "a1"}},
		},
		{
			name: "brace expansion earlier in the fragment swallows no separator",
			lines: []string{
				bash("2026-01-01T00:00:00Z", "echo ${X:-d}; "+begin+" -key task-11-a -session-token mf-t; "+begin+" -key task-11-b -session-token mf-t"),
				launch("2026-01-01T00:00:10Z", "a1"),
				launch("2026-01-01T00:00:11Z", "a2"),
			},
			want: []stampCall{{"mf-t", "task-11-a", "a1"}, {"mf-t", "task-11-b", "a2"}},
		},
		{
			name: "multiline loop expands across physical lines",
			lines: []string{
				bash("2026-01-01T00:00:00Z", "for g in 1 2;\ndo "+begin+" -key group-$g-impl -session-token mf-t;\ndone"),
				launch("2026-01-01T00:01:00.000Z", "a1"),
				launch("2026-01-01T00:01:00.005Z", "a2"),
			},
			want: []stampCall{{"mf-t", "group-1-impl", "a1"}, {"mf-t", "group-2-impl", "a2"}},
		},
		{
			name: "for inside quotes is prose beside a real begin",
			lines: []string{
				bash("2026-01-01T00:00:00Z", `echo "for g in 1 2; do `+begin+` -key fake-$g -session-token mf-t; done"; `+begin+` -key task-12-good -session-token mf-t`),
				launch("2026-01-01T00:00:10Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-12-good", "a1"}},
		},
		{
			name: "prefix and suffix strips of the loop variable resolve the key",
			lines: []string{
				bash("2026-01-01T00:00:00Z", `for k in "9:task-9-implementer" "11:task-11-implementer"; do `+begin+` -task ${k%%:*} -key ${k#*:} -session-token mf-t; done`),
				launch("2026-01-01T00:01:00.000Z", "a1"),
				launch("2026-01-01T00:01:00.005Z", "a2"),
			},
			want: []stampCall{{"mf-t", "task-9-implementer", "a1"}, {"mf-t", "task-11-implementer", "a2"}},
		},
		{
			name: "before and donezo are not keywords",
			lines: []string{
				bash("2026-01-01T00:00:00Z", "before x; donezo y; "+begin+" -key task-13-good -session-token mf-t"),
				launch("2026-01-01T00:00:10Z", "a1"),
			},
			want: []stampCall{{"mf-t", "task-13-good", "a1"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.jsonl")
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			deps := &stampRecordingDeps{}
			w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
			// One line per cycle, the way a live watcher meets them.
			for _, line := range tc.lines {
				appendLine(t, path, line)
				if _, err := w.RunOnce(context.Background()); err != nil {
					t.Fatalf("RunOnce: %v", err)
				}
			}
			if len(deps.stamps) != len(tc.want) {
				t.Fatalf("got stamps %+v, want %+v", deps.stamps, tc.want)
			}
			for i := range tc.want {
				if deps.stamps[i] != tc.want[i] {
					t.Errorf("stamp %d = %+v, want %+v", i, deps.stamps[i], tc.want[i])
				}
			}
		})
	}
}

// TestMessageStraddlingTwoReadsCountsOnce: Claude Code writes one API
// response as one line per content block, seconds apart, each repeating
// the response's usage. A read that ends between two of those lines must
// not let the next read count the response a second time -- kan-964's
// stored dispatch totals ran ~1.6x the transcript's on exactly this.
func TestMessageStraddlingTwoReadsCountsOnce(t *testing.T) {
	t.Parallel()
	line := func(id, ts string, input int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"%s","message":{"id":"%s","model":"m","usage":{"input_tokens":%d}}}`+"\n", ts, mainSessionID, id, input)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(line("msg_x", "2026-01-01T00:00:00Z", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	windows := &fakeWindowSource{bySession: openWindowForMainSession(1)}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), harvest.NoDeps{}, nil)
	runCycles(t, w, 1)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line("msg_x", "2026-01-01T00:00:05Z", 100) + line("msg_y", "2026-01-01T00:00:09Z", 7)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	runCycles(t, w, 1)

	if got := sink.totals[1].Main.Input; got != 107 {
		t.Fatalf("tokens.main.input = %v, want 107: msg_x's second line repeats its usage and must not count again", got)
	}
}

// TestMessageStraddlingTwoReadsCountsFinalOutput: a read that ends on a
// message's early line counts its streaming-time output; the next read's
// later line of that message carries the final count, and only what it
// adds over the count already counted is counted -- never dropped as a
// repeat (kan-988), never counted twice.
func TestMessageStraddlingTwoReadsCountsFinalOutput(t *testing.T) {
	t.Parallel()
	line := func(id, ts string, output int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"%s","message":{"id":"%s","model":"m","usage":{"input_tokens":100,"output_tokens":%d}}}`+"\n", ts, mainSessionID, id, output)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(line("msg_x", "2026-01-01T00:00:00Z", 4)), 0o644); err != nil {
		t.Fatal(err)
	}
	windows := &fakeWindowSource{bySession: openWindowForMainSession(1)}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), harvest.NoDeps{}, nil)
	runCycles(t, w, 1)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line("msg_x", "2026-01-01T00:00:05Z", 135)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	runCycles(t, w, 1)

	if got := sink.totals[1].Main.Output; got != 135 {
		t.Fatalf("tokens.main.output = %v, want 135: msg_x's later line carries its final output count", got)
	}
	if got := sink.totals[1].Main.Input; got != 100 {
		t.Fatalf("tokens.main.input = %v, want 100: msg_x's input is counted once", got)
	}
}

// TestMessageCarryOutlivesUserLine: a read whose last line is not an
// assistant message still carries the last message counted, so that
// message's repeat in the next read adds nothing a second time.
func TestMessageCarryOutlivesUserLine(t *testing.T) {
	t.Parallel()
	line := func(id, ts string, output int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"%s","message":{"id":"%s","model":"m","usage":{"input_tokens":100,"output_tokens":%d}}}`+"\n", ts, mainSessionID, id, output)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(line("msg_x", "2026-01-01T00:00:00Z", 4)), 0o644); err != nil {
		t.Fatal(err)
	}
	windows := &fakeWindowSource{bySession: openWindowForMainSession(1)}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(windows), harvest.NoDeps{}, nil)
	runCycles(t, w, 1)

	for _, chunk := range []string{
		line("msg_x", "2026-01-01T00:00:05Z", 135),
		`{"type":"user"}` + "\n",
		line("msg_x", "2026-01-01T00:00:09Z", 135),
	} {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(chunk); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		runCycles(t, w, 1)
	}

	if got := sink.totals[1].Main.Output; got != 135 {
		t.Fatalf("tokens.main.output = %v, want 135: msg_x's repeat after a user line must not count again", got)
	}
	if got := sink.totals[1].Main.Input; got != 100 {
		t.Fatalf("tokens.main.input = %v, want 100: msg_x's input is counted once", got)
	}
}

// lateStampDeps is a store whose dispatch row for one agent gains its
// agent id only when the watcher stamps it, the way a row begun after its
// agent had already run (kan-933's task-1-reviewer-fix-1 and
// task-2+3-reviewer-fix-1) does. prior is a window the agent already held
// before this stamp -- a resumed agent's earlier row.
type lateStampDeps struct {
	harvest.NoDeps
	fakeDispatchMetricsSink

	prior   []harvest.DispatchWindow
	stamped bool
}

func (d *lateStampDeps) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	return d.fakeDispatchMetricsSink.MergeDispatchMetrics(ctx, dispatchID, patch)
}

func (d *lateStampDeps) StampDispatchAgent(context.Context, string, string, string) (bool, error) {
	d.stamped = true
	return true, nil
}

func (d *lateStampDeps) DispatchWindowsForAgent(context.Context, string) ([]harvest.DispatchWindow, error) {
	out := append([]harvest.DispatchWindow(nil), d.prior...)
	if d.stamped {
		out = append(out, harvest.DispatchWindow{DispatchID: 7, AgentID: "a68cee7239419a7e7", StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	}
	return out, nil
}

// writeLateStampFixture writes an agent transcript already fully run, and
// returns the parent transcript path the begin and launch lines go to.
func writeLateStampFixture(t *testing.T, dir string) string {
	t.Helper()
	sub := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	line := `{"type":"assistant","timestamp":"2026-01-01T00:00:05Z","sessionId":"s","isSidechain":true,"agentId":"a68cee7239419a7e7","message":{"id":"m1","model":"claude-sonnet-5","usage":{"input_tokens":9,"output_tokens":2}}}` + "\n"
	if err := os.WriteFile(filepath.Join(sub, "agent-a68cee7239419a7e7.jsonl"), []byte(line), 0o644); err != nil {
		t.Fatalf("write agent transcript: %v", err)
	}
	return filepath.Join(dir, "session.jsonl")
}

// TestLateStampCreditsTheAgentFileAlreadyHarvested pins that an agent
// transcript harvested before its dispatch row carried the agent's id is
// credited once the stamp lands. Without it the row reads `not measured`
// forever: every batch of the file was committed against no window, and
// nothing re-reads bytes the offset has moved past.
func TestLateStampCreditsTheAgentFileAlreadyHarvested(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent := writeLateStampFixture(t, dir)
	deps := &lateStampDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if len(deps.merged) != 0 {
		t.Fatalf("merged before the stamp = %v, want none", deps.merged)
	}

	if err := os.WriteFile(parent, stampFixtureLines(stampBeginLine, stampLaunchLine), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}
	runCycles(t, w, 2)

	if deps.merged[7] != 1 {
		t.Fatalf("merged = %v, want exactly one merge on row 7 from the already-harvested agent file", deps.merged)
	}
	if !strings.Contains(string(deps.patches[7][0]), `"input":9`) {
		t.Errorf("patch = %s, want the agent file's input 9", deps.patches[7][0])
	}
}

// TestLateStampCreditsANestedAgentsFile pins the same credit for a launch
// a subagent made: Claude writes every agent of a session, a nested one
// included, flat under the session's one subagents/ directory, so the
// child's file sits beside its launcher's, never under a directory the
// launcher's own path names (the panel orchestrator launches the panel's
// reviewers, skills/flow/review-panel.md).
func TestLateStampCreditsANestedAgentsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent := writeLateStampFixture(t, dir)
	launcher := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-a1f2e3d4c5b6a7980.jsonl")
	deps := &lateStampDeps{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)

	if err := os.WriteFile(launcher, stampFixtureLines(stampBeginLine, stampLaunchLine), 0o644); err != nil {
		t.Fatalf("write launcher: %v", err)
	}
	runCycles(t, w, 2)

	if deps.merged[7] != 1 {
		t.Fatalf("merged = %v, want exactly one merge on row 7 from the nested agent's already-harvested file", deps.merged)
	}
}

// TestLateStampLeavesAResumedAgentsFileAlone pins the guard on that
// credit: where the agent already held a row, the harvested batches were
// credited to it, and crediting them again to the new row would count
// them twice.
func TestLateStampLeavesAResumedAgentsFileAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent := writeLateStampFixture(t, dir)
	deps := &lateStampDeps{prior: []harvest.DispatchWindow{{DispatchID: 3, AgentID: "a68cee7239419a7e7", StartedAt: mustParse(t, "2025-12-31T00:00:00Z")}}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if err := os.WriteFile(parent, stampFixtureLines(stampBeginLine, stampLaunchLine), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}
	runCycles(t, w, 2)

	if deps.merged[3] != 1 || deps.merged[7] != 0 {
		t.Fatalf("merged = %v, want one merge on the prior row 3 and none on the new row 7", deps.merged)
	}
}

// anchoredStampDeps is stampRecordingDeps whose store answers each key's
// row started_at from startedAt.
type anchoredStampDeps struct {
	stampRecordingDeps
	startedAt map[string]time.Time
}

func (d *anchoredStampDeps) DispatchStartedAt(ctx context.Context, sessionToken, key string) (time.Time, bool, error) {
	at, ok := d.startedAt[key]
	return at, ok, nil
}

// TestWatcherAnchorsALoneBeginAtItsRowsStartedAt is kan-1026's row 76: the
// begin closed a three-minute Bash call, so the call's transcript instant
// sat 42 s from another dispatch's launch made before the call and 3m14s
// from its own. Anchored at the row's started_at, the begin takes its own.
func TestWatcherAnchorsALoneBeginAtItsRowsStartedAt(t *testing.T) {
	t.Parallel()
	bash := func(ts, command string) string {
		c, err := json.Marshal(command)
		if err != nil {
			t.Fatalf("marshal command: %v", err)
		}
		return `{"type":"assistant","timestamp":"2026-10-23T` + ts + `","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	launch := func(ts, agentID string) string {
		return `{"type":"user","timestamp":"2026-10-23T` + ts + `","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agentID + `"}}`
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, stampFixtureLines(
		launch("09:36:33.893Z", "abe0a67c405742bad"),
		bash("09:37:15.000Z", "npx playwright test >/dev/null; flow record dispatch begin -change kan-1026 -role verifier -key visual-verify-fix-11-gymie -session-token mf-k1026r1"),
		launch("09:40:29.885Z", "a549fee896ec5faec"),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &anchoredStampDeps{startedAt: map[string]time.Time{
		"visual-verify-fix-11-gymie": mustParse(t, "2026-10-23T09:40:11Z"),
	}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	want := []stampCall{{"mf-k1026r1", "visual-verify-fix-11-gymie", "a549fee896ec5faec"}}
	if !reflect.DeepEqual(deps.stamps, want) {
		t.Errorf("stamps = %+v, want %+v", deps.stamps, want)
	}
}

// TestWatcherRetiresBeginsOfHookDeniedLaunches replays kan-995's panel
// round 1: two panel begins, both Agent calls denied by a PreToolUse hook
// whose user lines carry a string "toolUseResult", then the flake agent's
// launch, the panel's real launches, and the flake's own begin. The
// denied lines must decode, so both panel begins retire and only the
// flake begin stamps -- its own launch.
func TestWatcherRetiresBeginsOfHookDeniedLaunches(t *testing.T) {
	t.Parallel()
	bash := func(ts, command string) string {
		c, err := json.Marshal(command)
		if err != nil {
			t.Fatalf("marshal command: %v", err)
		}
		return `{"type":"assistant","timestamp":"2026-10-20T` + ts + `","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	agentCall := func(ts, id string) string {
		return `{"type":"assistant","timestamp":"2026-10-20T` + ts + `","sessionId":"s","message":{"model":"m","usage":{"input_tokens":1},"content":[{"type":"tool_use","id":"` + id + `","name":"Agent","input":{"prompt":"p"}}]}}`
	}
	denial := func(ts, id string) string {
		return `{"type":"user","timestamp":"2026-10-20T` + ts + `","sessionId":"s","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"PreToolUse:Agent hook error: Dispatch blocked"}]},"toolUseResult":"Error: PreToolUse:Agent hook error: Dispatch blocked"}`
	}
	launch := func(ts, agentID string) string {
		return `{"type":"user","timestamp":"2026-10-20T` + ts + `","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agentID + `"}}`
	}
	lines := []string{
		bash("00:35:51.286Z", `flow record dispatch begin -change kan-995 -role reviewer -key "panel-1-primary+principles" -slot "primary+principles" -session-token mf-k995 && flow record dispatch begin -change kan-995 -role reviewer -key "panel-1-test-sanity+performance" -slot "test-sanity+performance" -session-token mf-k995`),
		agentCall("00:36:03.257Z", "toolu_a"),
		denial("00:36:03.314Z", "toolu_a"),
		agentCall("00:36:11.607Z", "toolu_b"),
		denial("00:36:11.666Z", "toolu_b"),
		launch("00:36:21.557Z", "a0c94877856e38f6d"),
		launch("00:36:47.533Z", "ad7ad88ef851a442c"),
		launch("00:36:47.537Z", "a783c4dc147d1cd18"),
		bash("00:36:51.097Z", "flow record dispatch begin -change kan-995 -role panel-fix -key verify-flake-1 -session-token mf-k995"),
	}
	want := []stampCall{{"mf-k995", "verify-flake-1", "a0c94877856e38f6d"}}

	t.Run("one batch", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "session.jsonl")
		if err := os.WriteFile(path, stampFixtureLines(lines...), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		deps := &stampRecordingDeps{}
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if !reflect.DeepEqual(deps.stamps, want) {
			t.Errorf("stamps = %+v, want %+v", deps.stamps, want)
		}
	})

	t.Run("line by line", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "session.jsonl")
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		deps := &stampRecordingDeps{}
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
		for _, line := range lines {
			appendLine(t, path, line)
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
		}
		if !reflect.DeepEqual(deps.stamps, want) {
			t.Errorf("stamps = %+v, want %+v", deps.stamps, want)
		}
	})
}

// inlineBackfillDeps serves an inline window once its row exists and
// records every RestampInlineDispatch call.
type inlineBackfillDeps struct {
	harvest.NoDeps

	windows  []harvest.DispatchWindow
	restamps map[int64]json.RawMessage
	onLookup func() // runs on InlineDispatchID, after the watcher's read
}

func (d *inlineBackfillDeps) DispatchWindowsForSession(ctx context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	return d.windows, nil
}

func (d *inlineBackfillDeps) InlineDispatchID(ctx context.Context, sessionToken, key string) (int64, bool, error) {
	if sessionToken == "mf-x" && key == "task-1-implementer-fix-1" && len(d.windows) > 0 {
		if d.onLookup != nil {
			d.onLookup()
		}
		return 7, true, nil
	}
	return 0, false, nil
}

func (d *inlineBackfillDeps) RestampInlineDispatch(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	d.restamps[dispatchID] = patch
	return nil
}

func mainThreadLine(at string, output int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T%sZ","sessionId":"s","message":{"id":"m-%s","model":"m","usage":{"input_tokens":1,"output_tokens":%d}}}`, at, at, output)
}

func inlineWindow() harvest.DispatchWindow {
	end := time.Date(2026, 1, 1, 0, 2, 0, 0, time.UTC)
	return harvest.DispatchWindow{DispatchID: 7, AgentID: harvest.InlineAgentID, StartedAt: time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC), EndedAt: &end}
}

// mainOutput reads tokens.main.output off a metrics patch.
func mainOutput(t *testing.T, patch json.RawMessage) int64 {
	t.Helper()
	var p struct {
		Tokens struct {
			Main struct {
				Output int64 `json:"output"`
			} `json:"main"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(patch, &p); err != nil {
		t.Fatalf("decode patch %s: %v", patch, err)
	}
	return p.Tokens.Main.Output
}

// TestInlineDispatchPatchCreditsOnlyTheRowsWindow pins InlineDispatchPatch:
// only the main-thread records inside the row's window count, and a row no
// window carries is ErrNoInlineShare.
func TestInlineDispatchPatchCreditsOnlyTheRowsWindow(t *testing.T) {
	t.Parallel()
	raw := stampFixtureLines(mainThreadLine("00:00:10", 1), mainThreadLine("00:01:00", 2), mainThreadLine("00:03:00", 4))
	deps := &inlineBackfillDeps{windows: []harvest.DispatchWindow{inlineWindow()}}
	patch, err := harvest.InlineDispatchPatch(context.Background(), deps, raw, 7)
	if err != nil {
		t.Fatalf("InlineDispatchPatch: %v", err)
	}
	if got := mainOutput(t, patch); got != 2 {
		t.Errorf("tokens.main.output = %d, want 2", got)
	}
	if _, err := harvest.InlineDispatchPatch(context.Background(), deps, raw, 8); !errors.Is(err, harvest.ErrNoInlineShare) {
		t.Errorf("InlineDispatchPatch for an unwindowed id = %v, want ErrNoInlineShare", err)
	}
}

// settleRow is one row settleDeps serves.
type settleRow struct {
	id      int64
	endedAt time.Time
	agentID string
	// older is an earlier agentless row sharing the key, which a stamp by
	// (token, key) would also fill.
	older *settleRow
}

// settleDeps serves rows by key, honours only an inline stamp (so a time
// pairing never names a row's agent), and records every restamp.
type settleDeps struct {
	harvest.NoDeps

	rows     map[string]*settleRow
	windows  []harvest.DispatchWindow
	restamps map[int64]json.RawMessage
	inline   []harvest.InlineRow
	marks    []string // "<id> <reason>", every MarkDispatchUnattributed
}

func (d *settleDeps) ClosedUnmeasuredInlineRows(ctx context.Context, sessionID string, before time.Time) ([]harvest.InlineRow, error) {
	var out []harvest.InlineRow
	for _, r := range d.inline {
		if _, done := d.restamps[r.ID]; !done && !r.EndedAt.After(before) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *settleDeps) MarkDispatchUnattributed(ctx context.Context, id int64, reason string) error {
	d.marks = append(d.marks, fmt.Sprintf("%d %s", id, reason))
	return nil
}

func (d *settleDeps) DispatchEndedAt(ctx context.Context, sessionToken, key string) (int64, time.Time, string, bool, error) {
	r, ok := d.rows[key]
	if !ok {
		return 0, time.Time{}, "", false, nil
	}
	return r.id, r.endedAt, r.agentID, true, nil
}

// StampDispatchAgent mirrors the store: every agentless row under the key.
func (d *settleDeps) StampDispatchAgent(ctx context.Context, sessionToken, key, agentID string) (bool, error) {
	r, ok := d.rows[key]
	if !ok || agentID != harvest.InlineAgentID {
		return false, nil
	}
	stamped := false
	for ; r != nil; r = r.older {
		if r.agentID == "" {
			r.agentID, stamped = agentID, true
		}
	}
	return stamped, nil
}

func (d *settleDeps) MarkDispatchInline(ctx context.Context, id int64) (bool, error) {
	for _, r := range d.rows {
		for ; r != nil; r = r.older {
			if r.id == id && r.agentID == "" {
				r.agentID = harvest.InlineAgentID
				return true, nil
			}
		}
	}
	return false, nil
}

func (d *settleDeps) InlineDispatchID(ctx context.Context, sessionToken, key string) (int64, bool, error) {
	if r, ok := d.rows[key]; ok && r.agentID == harvest.InlineAgentID {
		return r.id, true, nil
	}
	return 0, false, nil
}

func (d *settleDeps) DispatchWindowsForSession(ctx context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	return d.windows, nil
}

func (d *settleDeps) RestampInlineDispatch(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	d.restamps[dispatchID] = patch
	return nil
}

// TestWatcherSettlesClosedRows pins kan-1023's rows 7562..7624: a closed
// agentless row no launch ran inside is stamped inline and measured; one a
// launch ran inside is left alone; an inline row with no share is written
// zero tokens; an open row, and one ended after the batch's newest record,
// settle in a later batch.
func TestWatcherSettlesClosedRows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	at := func(hms string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-01-01T"+hms+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	bash := func(hms, command string) string {
		c, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		return `{"type":"assistant","timestamp":"2026-01-01T` + hms + `Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	begin := func(key, extra string) string {
		return "flow record dispatch begin -change c -role implementer -key " + key + " -session-token mf-s" + extra
	}
	launch := `{"type":"user","timestamp":"2026-01-01T00:00:25Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"ab"}}`
	if err := os.WriteFile(path, stampFixtureLines(
		bash("00:00:20", begin("task-1-implementer", "")),
		launch,
		bash("00:01:10", begin("fix-a", "")),
		mainThreadLine("00:01:30", 5),
		bash("00:02:00", begin("fix-c", " -agent-id inline")),
		bash("00:02:30", begin("fix-d", "")),
		bash("00:02:40", begin("fix-e", "")),
		mainThreadLine("00:03:00", 1),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	endA, endC := at("00:01:50"), at("00:02:08")
	deps := &settleDeps{
		rows: map[string]*settleRow{
			"fix-a":              {id: 1, endedAt: at("00:01:50")},
			"task-1-implementer": {id: 2, endedAt: at("00:01:00")},
			"fix-c":              {id: 3, endedAt: at("00:02:08"), agentID: harvest.InlineAgentID},
			"fix-d":              {id: 4},
			"fix-e":              {id: 5, endedAt: at("00:10:00")},
		},
		windows: []harvest.DispatchWindow{
			{DispatchID: 1, AgentID: harvest.InlineAgentID, StartedAt: at("00:01:10"), EndedAt: &endA},
			{DispatchID: 3, AgentID: harvest.InlineAgentID, StartedAt: at("00:02:00"), EndedAt: &endC},
		},
		restamps: map[int64]json.RawMessage{},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if got := deps.rows["fix-a"].agentID; got != harvest.InlineAgentID {
		t.Errorf("fix-a agent = %q, want inline", got)
	}
	if p, ok := deps.restamps[1]; !ok || mainOutput(t, p) != 5 {
		t.Errorf("fix-a restamp = %s (%v), want output 5", p, ok)
	}
	if got := deps.rows["task-1-implementer"].agentID; got != "" {
		t.Errorf("a row a launch ran inside was stamped %q", got)
	}
	if _, ok := deps.restamps[2]; ok {
		t.Error("a row a launch ran inside was restamped")
	}
	var zero map[string]json.RawMessage
	if p, ok := deps.restamps[3]; !ok || json.Unmarshal(p, &zero) != nil || zero["tokens"] == nil || mainOutput(t, p) != 0 {
		t.Errorf("fix-c restamp = %s (%v), want a zero patch carrying tokens", p, ok)
	}
	for _, id := range []int64{4, 5} {
		if _, ok := deps.restamps[id]; ok {
			t.Errorf("row %d settled before it closed and was harvested past", id)
		}
	}

	deps.rows["fix-d"].endedAt = at("00:04:00")
	appendLine(t, path, mainThreadLine("00:11:00", 1))
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	for _, key := range []string{"fix-d", "fix-e"} {
		r := deps.rows[key]
		if _, ok := deps.restamps[r.id]; !ok || r.agentID != harvest.InlineAgentID {
			t.Errorf("%s not settled in the later batch: agent %q", key, r.agentID)
		}
	}
}

// TestWatcherSettleStampsOnlyTheCheckedRow pins the settle stamp to the
// row id DispatchEndedAt read: an older agentless row reusing the key,
// which a launch ran, keeps its empty agent.
func TestWatcherSettleStampsOnlyTheCheckedRow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	c, err := json.Marshal("flow record dispatch begin -change c -role implementer -key fix-a -session-token mf-s")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stampFixtureLines(
		`{"type":"assistant","timestamp":"2026-01-01T00:01:10Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(c)+`}}]}}`,
		mainThreadLine("00:03:00", 1),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	older := &settleRow{id: 1, endedAt: time.Date(2026, 1, 1, 0, 0, 50, 0, time.UTC)}
	deps := &settleDeps{
		rows:     map[string]*settleRow{"fix-a": {id: 2, endedAt: time.Date(2026, 1, 1, 0, 1, 50, 0, time.UTC), older: older}},
		restamps: map[int64]json.RawMessage{},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if got := deps.rows["fix-a"].agentID; got != harvest.InlineAgentID {
		t.Errorf("latest row agent = %q, want inline", got)
	}
	if older.agentID != "" {
		t.Errorf("older row sharing the key was stamped %q", older.agentID)
	}
}

// runVerifyListSettleFixture writes a parent transcript whose only begin for
// key verify is a run-verify-list.sh call -- the script begins its row
// inline itself, so no `flow record dispatch begin` reaches the transcript
// -- followed by the given main-thread turns, and runs one batch against a
// closed inline row ending at 00:05:00 (kan-1038).
func runVerifyListSettleFixture(t *testing.T, call string, turns ...string) *settleDeps {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	c, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	lines := append([]string{
		`{"type":"assistant","timestamp":"2026-01-01T00:01:00Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`,
	}, turns...)
	lines = append(lines, mainThreadLine("00:09:00", 1))
	if err := os.WriteFile(path, stampFixtureLines(lines...), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	start, end := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC), time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC)
	deps := &settleDeps{
		rows:     map[string]*settleRow{"verify": {id: 7, endedAt: end, agentID: harvest.InlineAgentID}},
		windows:  []harvest.DispatchWindow{{DispatchID: 7, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &end}},
		restamps: map[int64]json.RawMessage{},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return deps
}

// TestSettleClosedRowsMeasuresARunVerifyListRow: every parent turn inside a
// script-begun row's window is summed into its restamp, whatever the call's
// redirections; a row with no turn inside its window is restamped a zero
// patch that still carries tokens.
func TestSettleClosedRowsMeasuresARunVerifyListRow(t *testing.T) {
	t.Parallel()
	const call = "scripts/run-verify-list.sh /wt test c verify mf-s opus medium"
	turns := []string{mainThreadLine("00:02:00", 3), mainThreadLine("00:03:00", 4), mainThreadLine("00:04:00", 5)}
	cases := []struct {
		name  string
		call  string
		turns []string
		want  int64
	}{
		{"bare", call, turns, 12},
		{"redirected", call + " > /tmp/x 2>&1", turns, 12},
		{"piped", call + " 2>&1|grep -E 'exit [1-9]'", turns, 12},
		{"empty window", call, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := runVerifyListSettleFixture(t, tc.call, tc.turns...)
			var patch map[string]json.RawMessage
			p, ok := deps.restamps[7]
			if !ok || json.Unmarshal(p, &patch) != nil || patch["tokens"] == nil || mainOutput(t, p) != tc.want {
				t.Errorf("verify restamp = %s (%v), want output %d carrying tokens", p, ok, tc.want)
			}
		})
	}
}

// TestSettleClosedRowsWaitsOutAStaleEnd is kan-1040's verify row: a second
// run-verify-list.sh run under the row's key, begun after the first run's
// end, first reads that stale end -- before its own begin -- and must wait
// for the second run's end rather than settle a zero patch against it.
func TestSettleClosedRowsWaitsOutAStaleEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	call := func(at string) string {
		c, err := json.Marshal("scripts/run-verify-list.sh /wt test c verify mf-s opus medium")
		if err != nil {
			t.Fatal(err)
		}
		return `{"type":"assistant","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":` + string(c) + `}}]}}`
	}
	if err := os.WriteFile(path, stampFixtureLines(call("00:01:00"), mainThreadLine("00:02:00", 3), call("00:03:00")), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	start, staleEnd := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC), time.Date(2026, 1, 1, 0, 1, 30, 0, time.UTC)
	row := &settleRow{id: 7, endedAt: staleEnd, agentID: harvest.InlineAgentID}
	deps := &settleDeps{
		rows:     map[string]*settleRow{"verify": row},
		windows:  []harvest.DispatchWindow{{DispatchID: 7, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &staleEnd}},
		restamps: map[int64]json.RawMessage{},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	end := time.Date(2026, 1, 1, 0, 6, 0, 0, time.UTC)
	row.endedAt = end
	deps.windows[0].EndedAt = &end
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(stampFixtureLines(mainThreadLine("00:04:00", 4), mainThreadLine("00:09:00", 1))); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if p, ok := deps.restamps[7]; !ok || mainOutput(t, p) != 7 {
		t.Errorf("verify restamp = %s (%v), want output 7", p, ok)
	}
}

// recordingBackfillSink is a BackfillSink whose marker is never set and
// which keeps what CommitHarvestBackfill was handed.
type recordingBackfillSink struct{ committed []map[int64]json.RawMessage }

func (s *recordingBackfillSink) HarvestBackfillDone(context.Context, string) (bool, error) {
	return false, nil
}

func (s *recordingBackfillSink) CommitHarvestBackfill(_ context.Context, _ string, patches []map[int64]json.RawMessage) (bool, error) {
	s.committed = patches
	return true, nil
}

// TestStageGapBackfillSkipsATranscriptShorterThanItsOffset pins the
// back-fill's replaced-transcript skip: a file now shorter than its stored
// offset is passed over, never sliced past its end, and the back-fill
// commits nothing for it.
func TestStageGapBackfillSkipsATranscriptShorterThanItsOffset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	sink := newFakeHarvestSink()
	sink.offsets[path] = 1 << 20
	backfill := &recordingBackfillSink{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(&fakeWindowSource{}), harvest.NoDeps{}, nil)
	if err := w.BackfillStageGaps(context.Background(), backfill); err != nil {
		t.Fatalf("BackfillStageGaps: %v", err)
	}
	if len(backfill.committed) != 0 {
		t.Errorf("committed = %v, want nothing for a transcript shorter than its offset", backfill.committed)
	}
}

// TestJudgeInvocationsEndsLoopBodyAtAnyTerminator pins scanLoopBody's
// terminators: a `for` body ends at `;`, a lone `&` or a newline before
// `done` -- kan-1051 self-review, F7: verify-5's `( … ) & done` loop was
// never expanded, so its row stayed unmeasured. `&&` inside a body, and a
// quoted `& done`, never end it.
func TestJudgeInvocationsEndsLoopBodyAtAnyTerminator(t *testing.T) {
	t.Parallel()
	const call = `( set -a; $S/run-verify-list.sh $W $g $N verify-5 mf-x opus default </dev/null > l 2>&1 )`
	cases := map[string]string{
		"amp":       `for g in lint test; do ` + call + ` & done`,
		"semicolon": `for g in lint test; do ` + call + `; done`,
		"newline":   "for g in lint test; do " + call + "\ndone",
		"and-and":   `for g in lint test; do a && b && ` + call + `; done`,
		"quoted":    `for g in lint test; do echo '& done'; ` + call + `; done`,
	}
	for name, command := range cases {
		t.Run(name, func(t *testing.T) {
			got := harvest.JudgeInvocationsForTest(command, harvest.RunVerifyListBeginFromInvocationForTest)
			if len(got) != 2 {
				t.Fatalf("%d events, want 2: %+v", len(got), got)
			}
			for _, ev := range got {
				if ev.Key != "verify-5" || ev.SessionToken != "mf-x" {
					t.Fatalf("event %+v, want key verify-5 token mf-x", ev)
				}
			}
		})
	}
}

// TestSettleMeasuresAnInlineRowItsBeginCommandCannotName pins kan-1091's
// verifier rows: begun through a shell function, the run-verify-list call's
// key carries `$`, so no command-derived candidate names the row. The
// store's closed unmeasured inline rows are candidates too, so the row is
// still settled -- here with a zero patch, no parent turn falling inside it.
func TestSettleMeasuresAnInlineRowItsBeginCommandCannotName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	start := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	end := start.Add(30 * time.Second)
	command, err := json.Marshal(`run(){ r=$1; w=$2; flow-guard run-verify-list $w lint kan-1091 verify-fix-1-$r mf-s opus low; }; run a /wt/a`)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stampFixtureLines(
		`{"type":"assistant","timestamp":"2026-01-01T00:01:00Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(command)+`}}]}}`,
		mainThreadLine("00:03:00", 4),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &settleDeps{
		rows:     map[string]*settleRow{"verify-fix-1-a": {id: 9, endedAt: end, agentID: harvest.InlineAgentID}},
		windows:  []harvest.DispatchWindow{{DispatchID: 9, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &end}},
		restamps: map[int64]json.RawMessage{},
		inline:   []harvest.InlineRow{{ID: 9, SessionToken: "mf-s", Key: "verify-fix-1-a", StartedAt: start, EndedAt: end}},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	var zero map[string]json.RawMessage
	if p, ok := deps.restamps[9]; !ok || json.Unmarshal(p, &zero) != nil || zero["tokens"] == nil || mainOutput(t, p) != 0 {
		t.Fatalf("row 9 restamp = %s (%v), want a zero patch carrying tokens", p, ok)
	}
}

// metaGiveUpDeps answers agent-example0001's one row and records every
// per-row give-up stamp.
type metaGiveUpDeps struct {
	harvest.NoDeps
	marks []string
}

func (d *metaGiveUpDeps) DispatchWindowsForAgent(_ context.Context, agentID string) ([]harvest.DispatchWindow, error) {
	if agentID != "agent-example0001" {
		return nil, nil
	}
	return []harvest.DispatchWindow{{DispatchID: 7, AgentID: agentID}}, nil
}

func (d *metaGiveUpDeps) MarkDispatchUnattributed(_ context.Context, id int64, reason string) error {
	d.marks = append(d.marks, fmt.Sprintf("%d %s", id, reason))
	return nil
}

// TestGiveUpStampsTheRowsReason pins decision unattributed-reason-in-metrics:
// every give-up that loses a row's figures for good stamps the row's reason.
func TestGiveUpStampsTheRowsReason(t *testing.T) {
	t.Parallel()
	begins := func(t *testing.T, n int) (string, *settleDeps) {
		t.Helper()
		dir := t.TempDir()
		var lines []string
		rows := map[string]*settleRow{}
		for i := range n {
			key := fmt.Sprintf("fix-%d", i)
			c, err := json.Marshal("flow record dispatch begin -change c -role implementer -key " + key + " -session-token mf-s")
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, `{"type":"assistant","timestamp":"2026-01-01T00:00:20Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(c)+`}}]}}`)
			rows[key] = &settleRow{id: int64(i + 1)}
		}
		if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), stampFixtureLines(lines...), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		return dir, &settleDeps{rows: rows, restamps: map[int64]json.RawMessage{}}
	}
	run := func(t *testing.T, dir string, deps harvest.Deps) {
		t.Helper()
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
	}

	t.Run("settle candidate trimmed", func(t *testing.T) {
		t.Parallel()
		dir, deps := begins(t, 65)
		run(t, dir, deps)
		if !slices.Contains(deps.marks, "1 settle candidates overflowed") || slices.Contains(deps.marks, "2 settle candidates overflowed") {
			t.Errorf("marks = %v, want row 1 alone stamped `settle candidates overflowed`", deps.marks)
		}
	})
	t.Run("stamp pairing list dropped", func(t *testing.T) {
		t.Parallel()
		dir, deps := begins(t, 9)
		run(t, dir, deps)
		if !slices.Equal(deps.marks, []string{"1 launch pairing overflowed"}) {
			t.Errorf("marks = %v, want row 1 stamped `launch pairing overflowed`", deps.marks)
		}
	})
	t.Run("dropped row already naming an agent", func(t *testing.T) {
		t.Parallel()
		dir, deps := begins(t, 9)
		deps.rows["fix-0"].agentID = "agent-named"
		run(t, dir, deps)
		if len(deps.marks) != 0 {
			t.Errorf("marks = %v, want none: a dropped row naming an agent is someone else's to measure", deps.marks)
		}
	})
	t.Run("dispatch-meta sidecar given up", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		copyFixtureInto(t, dir, "session.jsonl", mainThreadFixture)
		copyFixtureInto(t, dir, filepath.Join("session", "subagents", "agent-abc123.jsonl"), sidechainFixture)
		deps := &metaGiveUpDeps{}
		w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{bySession: openWindowForMainSession(1)}), deps, nil)
		runCycles(t, w, 70)
		if !slices.Equal(deps.marks, []string{"7 dispatch-meta sidecar never arrived"}) {
			t.Errorf("marks = %v, want row 7 stamped once `dispatch-meta sidecar never arrived`", deps.marks)
		}
	})
}

// TestSettleOverflowDropsTheOldestBegin pins the begin-time sort ahead of the
// overflow trim: store rows are appended after the command-derived ones, so
// a trim by position alone would drop the newest begin, not the oldest.
func TestSettleOverflowDropsTheOldestBegin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	command, err := json.Marshal("flow record dispatch begin -change c -role implementer -key late -session-token mf-s")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stampFixtureLines(
		`{"type":"assistant","timestamp":"2026-01-01T00:05:00Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(command)+`}}]}}`,
		mainThreadLine("00:06:00", 1),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	deps := &settleDeps{rows: map[string]*settleRow{"late": {id: 1}}, restamps: map[int64]json.RawMessage{}}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 64 {
		key := fmt.Sprintf("store-%d", i)
		deps.rows[key] = &settleRow{id: int64(100 + i)}
		deps.inline = append(deps.inline, harvest.InlineRow{ID: int64(100 + i), SessionToken: "mf-s", Key: key, StartedAt: start.Add(time.Duration(i) * time.Second), EndedAt: start.Add(time.Minute)})
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if want := []string{"100 settle candidates overflowed"}; !slices.Equal(deps.marks, want) {
		t.Fatalf("marks = %v, want %v", deps.marks, want)
	}
}

// TestSettleCountsAStoreRowItsTranscriptBeginNamesOnce pins the de-dup of a
// closed inline store row against the transcript begin naming the same
// token and key: 63 store rows plus one row both sources name fill the
// candidate list exactly, so nothing overflows and no row is stamped.
func TestSettleCountsAStoreRowItsTranscriptBeginNamesOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	command, err := json.Marshal("flow record dispatch begin -change c -role implementer -key late -session-token mf-s")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stampFixtureLines(
		`{"type":"assistant","timestamp":"2026-01-01T00:05:00Z","sessionId":"s","message":{"model":"m","content":[{"type":"tool_use","name":"Bash","input":{"command":`+string(command)+`}}]}}`,
		mainThreadLine("00:06:00", 1),
	), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	deps := &settleDeps{rows: map[string]*settleRow{"late": {id: 1}}, restamps: map[int64]json.RawMessage{}}
	deps.inline = append(deps.inline, harvest.InlineRow{ID: 1, SessionToken: "mf-s", Key: "late", StartedAt: start.Add(5 * time.Minute), EndedAt: start.Add(5 * time.Minute)})
	for i := range 63 {
		key := fmt.Sprintf("store-%d", i)
		deps.rows[key] = &settleRow{id: int64(100 + i)}
		deps.inline = append(deps.inline, harvest.InlineRow{ID: int64(100 + i), SessionToken: "mf-s", Key: key, StartedAt: start.Add(time.Duration(i) * time.Second), EndedAt: start.Add(time.Minute)})
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(deps.marks) != 0 {
		t.Fatalf("marks = %v, want none: the row both sources name is one candidate", deps.marks)
	}
}

func TestSubagentPathNeverSettlesParentInlineRow(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	end := start.Add(30 * time.Second)
	if err := os.WriteFile(filepath.Join(sub, "agent-abc.jsonl"), []byte(`{"type":"assistant","timestamp":"2026-01-01T00:05:00Z","sessionId":"s","isSidechain":true,"agentId":"abc","message":{"id":"m9","model":"claude-sonnet-5","usage":{"input_tokens":20,"output_tokens":3}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deps := &settleDeps{
		rows:     map[string]*settleRow{"verify-fix-1-a": {id: 9, endedAt: end, agentID: harvest.InlineAgentID}},
		windows:  []harvest.DispatchWindow{{DispatchID: 9, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &end}},
		restamps: map[int64]json.RawMessage{},
		inline:   []harvest.InlineRow{{ID: 9, SessionToken: "mf-s", Key: "verify-fix-1-a", StartedAt: start, EndedAt: end}},
	}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := deps.restamps[9]; ok {
		t.Fatalf("subagent-only harvest restamped parent inline row 9: %s", p)
	}
}

// TestNoDepsReturnsZeroValuesAndNoError asserts, per method, that
// harvest.NoDeps{} is a real no-op -- nil error, zero-value result --
// rather than merely a value that compiles against harvest.Deps. Task
// 2's 40 rewritten call sites all rely on NoDeps being inert; a method
// that quietly returned a non-nil error would fail every one of them
// with a misleading message that pointed at the call site rather than
// here.
func TestNoDepsReturnsZeroValuesAndNoError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var d harvest.NoDeps

	if err := d.Price(ctx, 1); err != nil {
		t.Errorf("Price: got error %v, want nil", err)
	}

	tokens, err := d.UnresolvedSessionTokens(ctx)
	if err != nil {
		t.Errorf("UnresolvedSessionTokens: got error %v, want nil", err)
	}
	if tokens != nil {
		t.Errorf("UnresolvedSessionTokens: got %v, want nil map", tokens)
	}

	bound, err := d.BindSession(ctx, "token", "session")
	if err != nil {
		t.Errorf("BindSession: got error %v, want nil", err)
	}
	if bound != 0 {
		t.Errorf("BindSession: got bound=%d, want 0", bound)
	}

	if err := d.RecordSessionTokenGiveUp(ctx, "token", "reason", time.Now()); err != nil {
		t.Errorf("RecordSessionTokenGiveUp: got error %v, want nil", err)
	}

	giveUps, err := d.PersistedGiveUps(ctx)
	if err != nil {
		t.Errorf("PersistedGiveUps: got error %v, want nil", err)
	}
	if giveUps != nil {
		t.Errorf("PersistedGiveUps: got %v, want nil slice", giveUps)
	}

	if err := d.MarkDispatchesUnattributed(ctx, "token", "reason", 2); err != nil {
		t.Errorf("MarkDispatchesUnattributed: got error %v, want nil", err)
	}

	if err := d.MergeDispatchMetrics(ctx, 1, nil); err != nil {
		t.Errorf("MergeDispatchMetrics: got error %v, want nil", err)
	}

	windows, err := d.DispatchWindowsForSession(ctx, "session")
	if err != nil {
		t.Errorf("DispatchWindowsForSession: got error %v, want nil", err)
	}
	if windows != nil {
		t.Errorf("DispatchWindowsForSession: got %v, want nil slice", windows)
	}
}

// TestNoDepsIsUsableAsEveryConstituentInterface asserts that
// harvest.NoDeps{} satisfies each of the four interfaces harvest.Deps
// composes, individually -- so a Deps that has drifted from what it
// composes is caught here rather than at task 2's call sites.
func TestNoDepsIsUsableAsEveryConstituentInterface(t *testing.T) {
	t.Parallel()
	var (
		_ harvest.Pricer               = harvest.NoDeps{}
		_ harvest.SessionTokenBinder   = harvest.NoDeps{}
		_ harvest.DispatchMetricsSink  = harvest.NoDeps{}
		_ harvest.DispatchWindowSource = harvest.NoDeps{}
		_ harvest.Deps                 = harvest.NoDeps{}
	)
}

// spaMetricsFixturePatch is the one canonical harvest.MetricsPatch value
// both sides of the wire agree to test against: this package's own type,
// not a JSON literal that merely resembles it. Every field of both
// harvest.Bucket instances (Main and Sidechain) -- including the
// omitempty ones -- is distinct and non-zero, so a reader that sums the
// wrong fields, or reads the wrong bucket, produces a value that cannot
// be mistaken for a coincidentally-correct one, and so that every JSON
// key Bucket can produce actually appears in the committed fixture (see
// TestSPAFixtureBucketsCoverEveryBucketField below). MetricsPatch's own
// top-level omitempty fields (Models, Effort, Speed, Signals) are
// deliberately left zero and absent from the fixture -- this value
// exists to pin the token-bucket wire shape the SPA's token readers
// depend on, not every field MetricsPatch has ever grown.
var spaMetricsFixturePatch = harvest.MetricsPatch{
	Tokens: harvest.TokenDelta{
		Main: harvest.Bucket{
			Input: 600000, Output: 300000, CacheCreation: 50000,
			CacheCreation5m: 30000, CacheCreation1h: 15000, CacheCreationUnknown: 5000,
			CacheRead: 950000, Thinking: 10000,
		},
		Sidechain: harvest.Bucket{
			Input: 400000, Output: 100000, CacheCreation: 20000,
			CacheCreation5m: 12000, CacheCreation1h: 6000, CacheCreationUnknown: 2000,
			CacheRead: 300000, Thinking: 5000,
		},
	},
}

// spaMetricsFixturePath is stats/web/src/testdata/metricsPatchFixture.json,
// resolved relative to this package -- the one committed copy of the wire
// shape stats/web/src/metrics.test.ts imports directly, rather than
// hand-writing a JSON literal that is free to drift from what
// internal/harvest actually emits.
func spaMetricsFixturePath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "web", "src", "testdata", "metricsPatchFixture.json"))
	if err != nil {
		t.Fatalf("resolve fixture path: %v", err)
	}
	return path
}

// TestSPAMetricsFixtureMatchesTheWireShape is F2's seam test, one layer
// up from harvestshape_test.go's (internal/store's fixture is Go-native;
// this one is the SPA's, and TypeScript has no way to import a Go type
// directly). It guards stats/web/src/testdata/metricsPatchFixture.json
// against drifting from harvest.MetricsPatch, the same discipline task 24
// established for internal/store: a hand-written TypeScript literal
// standing in for the harvester's real shape is a second, private copy of
// the contract, and this is exactly the failure mode that let
// metrics.test.ts's old flat `{main: 90, sidechain: 60}` fixture pass
// against readers that could never work against a real bag.
//
// What this test actually catches, by comparing marshalled *values*: a
// renamed json tag, a field moved to a different nesting level, and a new
// field added without omitempty (it marshals to something on the fresh
// side and nothing on the stale committed side, so the byte comparison
// below fails). What it does NOT catch on its own: a new field added
// *with* omitempty that spaMetricsFixturePatch leaves at its zero value --
// that marshals to nothing on both sides, so this comparison stays
// byte-identical even though the wire shape has genuinely grown. Closing
// that blind spot is TestSPAFixtureBucketsCoverEveryBucketField below,
// which compares the *field set* harvest.Bucket declares (independent of
// omitempty and independent of any value) against the fixture's actual
// keys, so an omitempty field left at zero is a missing fixture key and
// fails rather than passing silently.
//
// Regenerate the fixture with:
//
//	UPDATE_METRICS_FIXTURE=1 go test ./internal/harvest/ -run TestSPAMetricsFixtureMatchesTheWireShape
//
// which writes the current marshalled shape of spaMetricsFixturePatch and
// always passes; run again without the env var to confirm it now matches.
func TestSPAMetricsFixtureMatchesTheWireShape(t *testing.T) {
	t.Parallel()
	want, err := json.MarshalIndent(spaMetricsFixturePatch, "", "  ")
	if err != nil {
		t.Fatalf("marshal MetricsPatch: %v", err)
	}
	want = append(want, '\n')

	path := spaMetricsFixturePath(t)

	if os.Getenv("UPDATE_METRICS_FIXTURE") != "" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		return
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read committed fixture %s: %v (run with UPDATE_METRICS_FIXTURE=1 to create it)", path, err)
	}

	var wantAny, gotAny any
	if err := json.Unmarshal(want, &wantAny); err != nil {
		t.Fatalf("unmarshal freshly marshalled patch: %v", err)
	}
	if err := json.Unmarshal(got, &gotAny); err != nil {
		t.Fatalf("unmarshal committed fixture: %v", err)
	}
	if !reflect.DeepEqual(wantAny, gotAny) {
		t.Fatalf(
			"stats/web/src/testdata/metricsPatchFixture.json has drifted from harvest.MetricsPatch's real wire shape.\n"+
				"committed:\n%s\nwant (from harvest.MetricsPatch):\n%s\n"+
				"regenerate with: UPDATE_METRICS_FIXTURE=1 go test ./internal/harvest/ -run TestSPAMetricsFixtureMatchesTheWireShape",
			got, want,
		)
	}
}

// jsonFieldNames returns the full set of JSON key names t's exported
// fields declare via their `json:"..."` tag -- with the omitempty option
// (or any other comma-separated option) stripped, so a field's presence
// here does not depend on whether its zero value happens to marshal to
// nothing. This is deliberately not a marshal-and-inspect approach: it
// reads the struct tags directly, so it reports every key the type CAN
// produce, not just the keys today's fixture value happens to produce.
func jsonFieldNames(t reflect.Type) map[string]bool {
	names := make(map[string]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name == "" || name == "-" {
			continue
		}
		names[name] = true
	}
	return names
}

// sortedKeys is a small formatting helper: a diagnostic listing keys in a
// stable, readable order rather than Go's randomised map iteration order.
func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestSPAFixtureBucketsCoverEveryBucketField is the structural half of
// TestSPAMetricsFixtureMatchesTheWireShape's guard, closing the blind
// spot that test's own doc comment names: a new harvest.Bucket field
// added with `json:",omitempty"` and left at its zero value in
// spaMetricsFixturePatch marshals to nothing on both the freshly
// marshalled side and the committed fixture, so the value-level byte
// comparison stays green even though the wire shape has genuinely grown.
func TestSPAFixtureBucketsCoverEveryBucketField(t *testing.T) {
	t.Parallel()
	path := spaMetricsFixturePath(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read committed fixture %s: %v", path, err)
	}

	var decoded struct {
		Tokens struct {
			Main      map[string]json.RawMessage `json:"main"`
			Sidechain map[string]json.RawMessage `json:"sidechain"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal committed fixture %s: %v", path, err)
	}

	want := jsonFieldNames(reflect.TypeOf(harvest.Bucket{}))

	for _, bucket := range []struct {
		name string
		got  map[string]json.RawMessage
	}{
		{"main", decoded.Tokens.Main},
		{"sidechain", decoded.Tokens.Sidechain},
	} {
		got := make(map[string]bool, len(bucket.got))
		for k := range bucket.got {
			got[k] = true
		}
		if !reflect.DeepEqual(want, got) {
			var missing, extra []string
			for k := range want {
				if !got[k] {
					missing = append(missing, k)
				}
			}
			for k := range got {
				if !want[k] {
					extra = append(extra, k)
				}
			}
			sort.Strings(missing)
			sort.Strings(extra)
			t.Errorf(
				"tokens.%s fixture keys = %v, want exactly %v (missing %v, extra %v) -- "+
					"a harvest.Bucket field with no non-zero value in spaMetricsFixturePatch "+
					"marshals to nothing and so is invisible to the byte-level comparison in "+
					"TestSPAMetricsFixtureMatchesTheWireShape; give it a non-zero value there "+
					"and regenerate the fixture with UPDATE_METRICS_FIXTURE=1",
				bucket.name, sortedKeys(got), sortedKeys(want), fmt.Sprint(missing), fmt.Sprint(extra),
			)
		}
	}
}
