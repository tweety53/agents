package harvest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// dispatchPassDeps is harvest.NoDeps plus the dispatch-grain pass's dependencies.
type dispatchPassDeps struct {
	harvest.NoDeps
	windows harvest.DispatchWindowSource
	sink    harvest.DispatchMetricsSink
}

func (d dispatchPassDeps) DispatchWindowsForSession(ctx context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	return d.windows.DispatchWindowsForSession(ctx, sessionID)
}

func (d dispatchPassDeps) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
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
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink, harvest.NewAttributor(stageWindows), dispatchPassDeps{
		windows: dispatchWindows,
		sink:    dispatchSink,
	}, nil)

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if dispatchSink.merged[1] != 1 || dispatchSink.merged[2] != 1 {
		t.Fatalf("merges = %v, want one patch per candidate dispatch", dispatchSink.merged)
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

func runCycles(t *testing.T, w *harvest.Watcher, n int) {
	t.Helper()
	for i := range n {
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce (cycle %d): %v", i, err)
		}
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

// stampRecordingDeps satisfies harvest.Deps by recording every stamp call,
// leaving every other method as NoDeps' no-op.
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

func (d *stampRecordingDeps) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (bool, error) {
	d.stamps = append(d.stamps, stampCall{sessionID, key, agentID})
	return true, nil
}

// stampFixtureLines builds a transcript's lines: one per argument, joined
// newline-terminated, so a test can state begin/launch lines and read
// their pairing off the result.
func stampFixtureLines(lines ...string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

const stampLaunchLine = `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a68cee7239419a7e7"}}`

// keyedLaunchLine is stampLaunchLine with a description naming its row.
const keyedLaunchLine = `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a68cee7239419a7e7","description":"task-1-implementer"}}`

// keyStampDeps answers StampSessionDispatchAgent true for the keys it
// holds and records every stamp.
type keyStampDeps struct {
	harvest.NoDeps

	rows  map[string]bool
	keyed []stampCall
}

func (d *keyStampDeps) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (bool, error) {
	if !d.rows[key] {
		return false, nil
	}
	d.keyed = append(d.keyed, stampCall{sessionID, key, agentID})
	return true, nil
}

// TestWatcherStampsALaunchByItsDescriptionKey: a launch whose description's
// first word names its row stamps that row, whatever order the launches
// arrive in.
func TestWatcherStampsALaunchByItsDescriptionKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	keys := []string{"panel-9-primary+principles", "panel-9-test-sanity+performance", "visual-verify-fixrun1-final-gymie"}
	launch := func(at, desc, agent string) string {
		return `{"type":"user","timestamp":"2026-01-01T` + at + `Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `","description":"` + desc + `"}}`
	}
	if err := os.WriteFile(path, stampFixtureLines(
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
}

// TestWatcherStampsATaskDescribedLaunchByItsPrefix: a launch described
// "Task 13/13 (...)" stamps by the prefix "task-13-" instead of the key
// "Task".
func TestWatcherStampsATaskDescribedLaunchByItsPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc, prefix string
	}{
		{"Task 13/13 (visual-verify fixes)", "task-13-"},
		{"Tasks 2+3+5+8/12 (review)", "task-2+3+5+8-"},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.jsonl")
			launch := `{"type":"user","timestamp":"2026-01-01T00:01:25Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"afd","description":"` + tc.desc + `"}}`
			if err := os.WriteFile(path, stampFixtureLines(launch), 0o644); err != nil {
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
		})
	}
}

// TestWatcherStampsLoopLaunchByItsKey: a fix-loop launch, whose begin the
// PreToolUse hook recorded and no transcript command carries, stamps the
// row its prompt's Key line names and nothing else.
func TestWatcherStampsLoopLaunchByItsKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	loopLaunch := `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"aloop1","prompt":"Before anything else, read the baseline.\n\nKey: self-review-kan-1-plan\n\nPlan it."}}`
	if err := os.WriteFile(path, stampFixtureLines(loopLaunch), 0o644); err != nil {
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
		t.Errorf("the loop launch also stamped by key: %+v", deps.stamps)
	}
}

// TestWatcherLeavesAKeylessLaunchUnstamped is the silence case: a launch
// whose description names no row stamps nothing -- there is no row to name,
// and guessing one would be a misattribution.
func TestWatcherLeavesAKeylessLaunchUnstamped(t *testing.T) {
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

func (d *lateStampDeps) StampSessionDispatchAgent(context.Context, string, string, string) (bool, error) {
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

	if err := os.WriteFile(parent, stampFixtureLines(keyedLaunchLine), 0o644); err != nil {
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

	if err := os.WriteFile(launcher, stampFixtureLines(keyedLaunchLine), 0o644); err != nil {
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
	if err := os.WriteFile(parent, stampFixtureLines(keyedLaunchLine), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}
	runCycles(t, w, 2)

	if deps.merged[3] != 1 || deps.merged[7] != 0 {
		t.Fatalf("merged = %v, want one merge on the prior row 3 and none on the new row 7", deps.merged)
	}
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
	t.Run("dropped row already naming an agent", func(t *testing.T) {
		t.Parallel()
		dir, deps := begins(t, 65)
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
