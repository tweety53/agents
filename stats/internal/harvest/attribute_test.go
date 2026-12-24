package harvest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
)

func mustParse(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ts
}

func ptrTime(t time.Time) *time.Time { return &t }

// clk is a clock time ("10:04:00") on 2026-01-01.
func clk(t *testing.T, clock string) time.Time {
	t.Helper()
	return mustParse(t, "2026-01-01T"+clock+"Z")
}

// fakeWindowSource answers WindowsForSession from a fixed map; calls records
// every session asked about.
type fakeWindowSource struct {
	bySession map[string][]harvest.Window
	calls     []string
	err       error
}

func (f *fakeWindowSource) WindowsForSession(_ context.Context, sessionID string) ([]harvest.Window, error) {
	f.calls = append(f.calls, sessionID)
	if f.err != nil {
		return nil, f.err
	}
	return f.bySession[sessionID], nil
}

var _ harvest.WindowSource = (*fakeWindowSource)(nil)

const mainSessionID = "session-main-a1b2c3"

// mainThreadRecords parses the main-thread fixture: six mainSessionID records
// plus a seventh from an unregistered session. sidechainRecords parses the
// four-record sidechain fixture (00:05:00.5 to 00:05:03.5).
func mainThreadRecords(t *testing.T) []harvest.Record {
	t.Helper()
	complete, _ := harvest.SplitCompleteLines(readFixture(t, mainThreadFixture))
	return harvest.ParseAssistantRecords(complete)
}

func sidechainRecords(t *testing.T) []harvest.Record {
	t.Helper()
	complete, _ := harvest.SplitCompleteLines(readFixture(t, sidechainFixture))
	return harvest.ParseAssistantRecords(complete)
}

func bothFixtures(t *testing.T) []harvest.Record {
	t.Helper()
	return append(mainThreadRecords(t), sidechainRecords(t)...)
}

// stageDeltas attributes records at the stage grain against windows of mainSessionID.
func stageDeltas(t *testing.T, windows []harvest.Window, recs []harvest.Record) map[int64]harvest.Delta {
	t.Helper()
	src := &fakeWindowSource{bySession: map[string][]harvest.Window{mainSessionID: windows}}
	deltas, err := harvest.NewAttributor(src).Attribute(context.Background(), recs)
	if err != nil {
		t.Fatalf("Attribute: %v", err)
	}
	return deltas
}

func wideWindow(id int64) harvest.Window {
	return harvest.Window{StageRunID: id, SessionID: mainSessionID, StartedAt: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC),
		EndedAt: ptrTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))}
}

func opusInput(at time.Time, input int64) harvest.Record {
	return harvest.Record{Timestamp: at, SessionID: mainSessionID, Usage: harvest.Usage{InputTokens: input}}
}

var (
	fixtureMain = harvest.Bucket{Input: 109, Output: 1650, CacheCreation: 33063, CacheCreation1h: 33063, CacheRead: 109042}
	fixtureSide = harvest.Bucket{Input: 8, Output: 125, CacheCreation: 35348, CacheCreation5m: 35348, CacheRead: 77676}
)

func TestAttributeFixtureTotals(t *testing.T) {
	t.Parallel()
	src := &fakeWindowSource{bySession: map[string][]harvest.Window{mainSessionID: {wideWindow(9)}}}
	deltas, err := harvest.NewAttributor(src).Attribute(context.Background(), bothFixtures(t))
	if err != nil {
		t.Fatalf("Attribute: %v", err)
	}
	// The seventh record's session has no window: only run 9 appears.
	if len(deltas) != 1 {
		t.Fatalf("deltas = %v, want exactly stage run 9", deltas)
	}
	d := deltas[9]
	if d.Total.Main != fixtureMain || d.Total.Sidechain != fixtureSide {
		t.Errorf("total = %+v, want main %+v sidechain %+v", d.Total, fixtureMain, fixtureSide)
	}
	opus, sonnet := d.Models["claude-opus-5"], d.Models["claude-sonnet-5"]
	if len(d.Models) != 2 || opus.Main != fixtureMain || opus.Sidechain != (harvest.Bucket{}) ||
		sonnet.Sidechain != fixtureSide || sonnet.Main != (harvest.Bucket{}) {
		t.Errorf("models = %+v, want opus-5 carrying main and sonnet-5 carrying sidechain", d.Models)
	}
	seen := map[string]int{}
	for _, s := range src.calls {
		seen[s]++
	}
	if len(seen) != 2 || seen[mainSessionID] != 1 {
		t.Errorf("WindowsForSession calls = %v, want one per session (two sessions)", src.calls)
	}
}

func TestAttributePropagatesWindowSourceFailure(t *testing.T) {
	t.Parallel()
	_, err := harvest.NewAttributor(&fakeWindowSource{err: errors.New("window source unavailable")}).Attribute(context.Background(), mainThreadRecords(t))
	if err == nil {
		t.Fatal("expected an error from a failing WindowSource, got nil")
	}
}

func TestMessageOutsideItsWindowIntervalIsNotAttributed(t *testing.T) {
	t.Parallel()
	w := harvest.Window{StageRunID: 7, SessionID: mainSessionID, StartedAt: mustParse(t, "2020-01-01T00:00:00Z"),
		EndedAt: ptrTime(mustParse(t, "2020-01-01T00:00:01Z")), ChangeFinishedAt: ptrTime(mustParse(t, "2020-01-01T00:00:02Z"))}
	if deltas := stageDeltas(t, []harvest.Window{w}, mainThreadRecords(t)); len(deltas) != 0 {
		t.Fatalf("deltas = %v, want empty: every record falls outside the one window", deltas)
	}
}

func gapRecord(t *testing.T, clock string, input int64) harvest.Record {
	t.Helper()
	r := opusInput(clk(t, clock), input)
	r.MessageID = "msg-" + clock
	return r
}

// gapWindow is stage run id's window over [from, to) on 2026-01-01; "" for
// to means open, "" for finished means the change is unfinished.
func gapWindow(t *testing.T, id int64, from, to, finished string) harvest.Window {
	t.Helper()
	w := harvest.Window{StageRunID: id, Attempt: 1, SessionID: mainSessionID, StartedAt: clk(t, from)}
	if to != "" {
		w.EndedAt = ptrTime(clk(t, to))
	}
	if finished != "" {
		w.ChangeFinishedAt = ptrTime(clk(t, finished))
	}
	return w
}

func inputByRun[D any](deltas map[int64]D, input func(D) int64) map[int64]int64 {
	got := map[int64]int64{}
	for id, d := range deltas {
		if n := input(d); n != 0 {
			got[id] = n
		}
	}
	return got
}

func stageInput(deltas map[int64]harvest.Delta) map[int64]int64 {
	return inputByRun(deltas, func(d harvest.Delta) int64 { return d.Total.Main.Input })
}

func TestRecordInNoWindowFollowsTheGapRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		windows func(t *testing.T) []harvest.Window
		recs    func(t *testing.T) []harvest.Record
		want    map[int64]int64
	}{
		{"between windows goes to the last begun stage", func(t *testing.T) []harvest.Window {
			return []harvest.Window{gapWindow(t, 1, "10:00:00", "10:01:00", ""), gapWindow(t, 2, "10:05:00", "10:06:00", "")}
		}, func(t *testing.T) []harvest.Record {
			return []harvest.Record{gapRecord(t, "10:04:00", 3), gapRecord(t, "10:07:00", 5)}
		},
			map[int64]int64{1: 3, 2: 5}},
		{"inside a window ignores the fallback", func(t *testing.T) []harvest.Window {
			return []harvest.Window{gapWindow(t, 1, "10:00:00", "", ""), gapWindow(t, 2, "10:05:00", "10:06:00", "")}
		}, func(t *testing.T) []harvest.Record { return []harvest.Record{gapRecord(t, "10:10:00", 7)} },
			map[int64]int64{1: 7}},
		{"before the first window is nobody's", func(t *testing.T) []harvest.Window {
			return []harvest.Window{gapWindow(t, 1, "10:00:00", "10:01:00", "")}
		}, func(t *testing.T) []harvest.Record { return []harvest.Record{gapRecord(t, "09:59:00", 3)} },
			map[int64]int64{}},
		{"after the change finished is nobody's", func(t *testing.T) []harvest.Window {
			return []harvest.Window{gapWindow(t, 1, "10:00:00", "10:01:00", "10:08:00"), gapWindow(t, 2, "10:05:00", "10:06:00", "10:08:00")}
		}, func(t *testing.T) []harvest.Record {
			return []harvest.Record{gapRecord(t, "10:07:00", 3), gapRecord(t, "10:09:00", 5)}
		},
			map[int64]int64{2: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stageInput(stageDeltas(t, tc.windows(t), tc.recs(t))); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("main input by run = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBoundaryStraddlingMessagesSplitByTimestamp(t *testing.T) {
	t.Parallel()
	boundary := mustParse(t, "2026-01-01T00:00:05Z") // between fixture messages 3 and 4
	start, end := mustParse(t, "2025-12-01T00:00:00Z"), mustParse(t, "2026-06-01T00:00:00Z")
	deltas := stageDeltas(t, []harvest.Window{
		{StageRunID: 101, SessionID: mainSessionID, StartedAt: start, EndedAt: ptrTime(boundary)},
		{StageRunID: 102, SessionID: mainSessionID, StartedAt: boundary, EndedAt: ptrTime(end)},
	}, mainThreadRecords(t))
	before, after := deltas[101].Total.Main, deltas[102].Total.Main
	if before.Input != 6 || before.Output != 906 || after.Input != 103 || after.Output != 744 {
		t.Errorf("before = %+v, after = %+v, want input 6/output 906 then input 103/output 744", before, after)
	}
}

func TestWindowChoiceIsIndependentOfListOrder(t *testing.T) {
	t.Parallel()
	win := func(id int64, attempt int, start string, end *time.Time) harvest.Window {
		return harvest.Window{StageRunID: id, SessionID: mainSessionID, Attempt: attempt, StartedAt: mustParse(t, start), EndedAt: end}
	}
	seam := ptrTime(mustParse(t, "2026-07-26T15:25:40Z"))
	for _, tc := range []struct {
		name    string
		a, b    harvest.Window
		at      string
		wantWin int64
	}{
		{"a record on the seam goes to the window starting there",
			win(1, 0, "2026-07-26T15:25:00Z", seam), win(2, 0, "2026-07-26T15:25:40Z", nil), "2026-07-26T15:25:40Z", 2},
		{"overlapping open windows prefer the latest start",
			win(1, 1, "2026-07-26T15:00:00Z", nil), win(2, 1, "2026-07-26T15:10:00Z", nil), "2026-07-26T15:25:00Z", 2},
		{"a same-instant start falls back to the highest attempt",
			win(1, 1, "2026-07-26T15:00:00Z", nil), win(2, 2, "2026-07-26T15:00:00Z", nil), "2026-07-26T15:01:00Z", 2},
		{"the latest start outranks a higher attempt",
			win(1, 5, "2026-07-26T15:00:00Z", nil), win(2, 1, "2026-07-26T15:10:00Z", nil), "2026-07-26T15:25:00Z", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, order := range [][]harvest.Window{{tc.a, tc.b}, {tc.b, tc.a}} {
				deltas := stageDeltas(t, order, []harvest.Record{opusInput(mustParse(t, tc.at), 1)})
				if _, ok := deltas[tc.wantWin]; !ok || len(deltas) != 1 {
					t.Errorf("order %d,%d: deltas = %v, want only run %d", order[0].StageRunID, order[1].StageRunID, deltas, tc.wantWin)
				}
			}
		})
	}
}

func TestWindowIntervalIsHalfOpen(t *testing.T) {
	t.Parallel()
	start, end := mustParse(t, "2026-01-01T00:00:00Z"), mustParse(t, "2026-01-01T01:00:00Z")
	for _, tc := range []struct {
		name string
		ts   time.Time
		want bool
	}{
		{"at start", start, true},
		{"just before end", end.Add(-time.Nanosecond), true},
		{"at end", end, false},
		{"just after end", end.Add(time.Nanosecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := harvest.Window{StageRunID: 1, SessionID: mainSessionID, StartedAt: start, EndedAt: &end, ChangeFinishedAt: &end}
			if got := len(stageDeltas(t, []harvest.Window{w}, []harvest.Record{opusInput(tc.ts, 1)})) == 1; got != tc.want {
				t.Errorf("attributed = %v, want %v", got, tc.want)
			}
		})
	}
}

// A record carrying no model counts toward Total but fills no Models key;
// one with no agent id creates no Dispatches entry; models and dispatch
// models are keyed by the canonical lowercase name.
func TestAttributeKeysByModelAndAgent(t *testing.T) {
	t.Parallel()
	side := func(sec int, agent, model string, input int64) harvest.Record {
		r := opusInput(mustParse(t, fmt.Sprintf("2026-01-01T00:00:0%dZ", sec)), input)
		r.IsSidechain, r.AgentID, r.Model = true, agent, model
		return r
	}
	main := func(sec int, model string, input int64) harvest.Record {
		r := side(sec, "", model, input)
		r.IsSidechain = false
		return r
	}
	d := stageDeltas(t, []harvest.Window{wideWindow(5)}, []harvest.Record{
		main(0, "", 7), main(1, "claude-opus-5", 11),
		side(2, "a1", "claude-opus-5", 5), side(3, "a1", "Claude-Opus-5-5", 1), side(4, "a2", "CLAUDE-OPUS-5", 9),
	})[5]
	if d.Total.Main.Input != 18 || d.Total.Sidechain.Input != 15 {
		t.Errorf("total = %+v, want main 18 (the model-less record included) and sidechain 15", d.Total)
	}
	if len(d.Models) != 2 || d.Models["claude-opus-5"].Main.Input != 11 || d.Models["claude-opus-5"].Sidechain.Input != 14 ||
		d.Models["claude-opus-5-5"].Sidechain.Input != 1 {
		t.Errorf("models = %+v, want one canonical bucket per model and none for no model", d.Models)
	}
	if len(d.Dispatches) != 2 || d.Dispatches["a1"].Sidechain.Input != 6 || d.Dispatches["a2"].Sidechain.Input != 9 {
		t.Errorf("dispatches = %+v, want a1=6 and a2=9 only", d.Dispatches)
	}
	if want := map[string]string{"a1": "claude-opus-5-5", "a2": "claude-opus-5"}; !reflect.DeepEqual(d.DispatchModels, want) {
		t.Errorf("DispatchModels = %v, want %v (newest record, lowercase)", d.DispatchModels, want)
	}
}

func TestAttributeRecordsUnknownCacheSplitSeparately(t *testing.T) {
	t.Parallel()
	r := opusInput(mustParse(t, "2026-01-01T00:00:01Z"), 1)
	r.Usage.CacheCreationInputTokens = 500 // CacheSplitKnown stays false
	main := stageDeltas(t, []harvest.Window{wideWindow(99)}, []harvest.Record{r})[99].Total.Main
	if main.CacheCreationUnknown != 500 || main.CacheCreation5m != 0 || main.CacheCreation1h != 0 || main.CacheCreation != 500 {
		t.Errorf("main = %+v, want the whole 500 under cache_creation_unknown and in the collapsed total", main)
	}
}

// Speed is the last non-empty value; Effort is the last main-session one,
// never a sidechain record's.
func TestAttributeCapturesSpeedAndMainSessionEffort(t *testing.T) {
	t.Parallel()
	rec := func(sec int, speed, effort string, side bool) harvest.Record {
		r := opusInput(mustParse(t, fmt.Sprintf("2026-01-01T00:00:0%dZ", sec)), 1)
		r.Usage.Speed, r.Effort, r.IsSidechain = speed, effort, side
		if side {
			r.AgentID = "a1"
		}
		return r
	}
	d := stageDeltas(t, []harvest.Window{wideWindow(7)}, []harvest.Record{
		rec(1, "standard", "medium", false), rec(2, "fast", "low", false), rec(3, "", "high", true),
	})[7]
	if d.Speed != "fast" || d.Effort != "low" {
		t.Errorf("speed = %q, effort = %q, want fast and low", d.Speed, d.Effort)
	}
}

// ---- dispatch grain ----

// A sidechain record with only its stream-start usage still adds the output
// it recorded; the dispatch keeps the newest record's model whatever the batch order.
func TestDispatchCountsStreamStartOutputAndKeepsNewestModel(t *testing.T) {
	t.Parallel()
	at := mustParse(t, "2026-01-01T00:00:05Z")
	mk := func(ts time.Time, model string, u harvest.Usage) harvest.Record {
		return harvest.Record{Timestamp: ts, SessionID: mainSessionID, IsSidechain: true, Model: model, Usage: u}
	}
	deltas := harvest.AttributeAgentFileRecordsForTest([]harvest.DispatchWindow{{DispatchID: 5, StartedAt: at.Add(-5 * time.Second)}}, []harvest.Record{
		mk(at, "claude-opus-5-5", harvest.Usage{InputTokens: 5, OutputTokens: 28, ThinkingTokens: 9}),
		mk(at.Add(-3*time.Second), "claude-opus-5", harvest.Usage{InputTokens: 7, OutputTokens: 400, ThinkingTokens: 50}),
	})
	if got := deltas[5].Tokens.Sidechain; got.Input != 12 || got.Output != 428 || got.Thinking != 59 {
		t.Errorf("sidechain = %+v, want input 12, output 428, thinking 59", got)
	}
	if got := deltas[5].ModelVersion; got != "claude-opus-5-5" {
		t.Errorf("ModelVersion = %q, want claude-opus-5-5 (the newest record's)", got)
	}
}

// One agent id on two rows: each record goes to the latest row begun by its
// time, main-thread records to neither.
func TestAttributeAgentFileRecordsSplitsAResumedAgentByTime(t *testing.T) {
	t.Parallel()
	t0 := mustParse(t, "2026-11-14T12:00:00Z")
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	windows := []harvest.DispatchWindow{
		{DispatchID: 1, AgentID: "a1", StartedAt: t0, EndedAt: ptrTime(at(10))},
		{DispatchID: 2, AgentID: "a1", StartedAt: at(12), EndedAt: ptrTime(at(14))},
	}
	rec := func(m int, input int64) harvest.Record {
		r := opusInput(at(m), input)
		r.IsSidechain, r.AgentID = true, "a1"
		return r
	}
	deltas := harvest.AttributeAgentFileRecordsForTest(windows, []harvest.Record{
		rec(13, 200), rec(5, 1), rec(11, 4), rec(12, 30), opusInput(at(5), 1000),
	})
	got := inputByRun(deltas, func(d harvest.DispatchDelta) int64 { return d.Tokens.Main.Input + d.Tokens.Sidechain.Input })
	if want := map[int64]int64{1: 5, 2: 230}; !reflect.DeepEqual(got, want) {
		t.Errorf("input by row = %v, want %v", got, want)
	}
}

// ---- agent files ----

type fakeAgentWindowSource struct {
	byAgent map[string][]harvest.DispatchWindow
}

func (f *fakeAgentWindowSource) DispatchWindowsForAgent(_ context.Context, agentID string) ([]harvest.DispatchWindow, error) {
	return f.byAgent[agentID], nil
}

// agentFileDeps is harvest.NoDeps plus agent-keyed windows and a metrics sink.
type agentFileDeps struct {
	harvest.NoDeps
	src  harvest.AgentWindowSource
	sink harvest.DispatchMetricsSink
}

func (d agentFileDeps) DispatchWindowsForAgent(ctx context.Context, agentID string) ([]harvest.DispatchWindow, error) {
	return d.src.DispatchWindowsForAgent(ctx, agentID)
}

func (d agentFileDeps) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	return d.sink.MergeDispatchMetrics(ctx, dispatchID, patch)
}

func agentLine(ts, session, agent, model string) string {
	return `{"type":"assistant","timestamp":"` + ts + `","sessionId":"` + session + `","agentId":"` + agent + `","isSidechain":true,"message":{"model":"` + model + `","usage":{"input_tokens":9,"output_tokens":2}}}` + "\n"
}

// A batch read from a per-agent transcript credits the dispatch rows its
// file's agentId resolves to.
func TestAttributeDispatchesRoutesAgentFileBatchesDirectly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "sess-x", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir subagents: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "agent-agent-one.jsonl"), []byte(agentLine("2026-01-01T00:05:00Z", "sess-parent", "agent-one", "claude-opus-5")), 0o644); err != nil {
		t.Fatalf("write agent transcript: %v", err)
	}
	agentWindows := &fakeAgentWindowSource{byAgent: map[string][]harvest.DispatchWindow{
		"agent-one": {{DispatchID: 7, AgentID: "agent-one", StartedAt: mustParse(t, "2026-01-01T00:00:00Z")}},
	}}
	dispatchSink := &fakeDispatchMetricsSink{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, newFakeHarvestSink(),
		harvest.NewAttributor(&fakeWindowSource{bySession: map[string][]harvest.Window{}}), agentFileDeps{src: agentWindows, sink: dispatchSink}, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(dispatchSink.merged) != 1 || dispatchSink.merged[7] != 1 {
		t.Fatalf("merged = %v, want exactly one merge on row 7", dispatchSink.merged)
	}
}

// A coordinator's run and a later executor's run, begun under different session
// tokens, are open at once in one session. A Window carries no token: messages
// after the executor's begin go to its run, whichever agent sent them, and the
// executor's dispatch row gets its own usage by agent id.
func TestConcurrentCoordinatorAndExecutorRunsAttributeByStart(t *testing.T) {
	t.Parallel()
	const session, coordinator, executor = "sess-parent", 1, 2
	dir := t.TempDir()
	sub := filepath.Join(dir, session, "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir subagents: %v", err)
	}
	mainLine := func(ts string, input int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,"message":{"model":"claude-opus-5","usage":{"input_tokens":%d}}}`+"\n", ts, session, input)
	}
	for path, body := range map[string]string{
		filepath.Join(dir, session+".jsonl"):        mainLine("2026-01-01T10:01:00Z", 3) + mainLine("2026-01-01T10:06:00Z", 5),
		filepath.Join(sub, "agent-agent-one.jsonl"): agentLine("2026-01-01T10:07:00Z", session, "agent-one", "claude-opus-5"),
	} {
		// The harness writes an effort on every line; only a served one is a dispatch row's.
		body = strings.ReplaceAll(body, `{"type":"assistant",`, `{"type":"assistant","effort":"high",`)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	stages := &fakeWindowSource{bySession: map[string][]harvest.Window{session: {
		{StageRunID: coordinator, SessionID: session, StartedAt: clk(t, "10:00:00")},
		{StageRunID: executor, SessionID: session, StartedAt: clk(t, "10:05:00")},
	}}}
	agents := &fakeAgentWindowSource{byAgent: map[string][]harvest.DispatchWindow{
		"agent-one": {{DispatchID: 7, AgentID: "agent-one", StartedAt: clk(t, "10:05:00")}},
	}}
	sink, dispatchSink := newFakeHarvestSink(), &fakeDispatchMetricsSink{}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, sink,
		harvest.NewAttributor(stages), agentFileDeps{src: agents, sink: dispatchSink}, nil)
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if got := sink.totals[coordinator]; got.Main.Input != 3 || got.Sidechain.Input != 0 {
		t.Errorf("coordinator's run = %+v, want main input 3 only", got)
	}
	if got := sink.totals[executor]; got.Main.Input != 5 || got.Sidechain.Input != 9 {
		t.Errorf("executor's run = %+v, want main input 5, sidechain input 9", got)
	}
	if len(dispatchSink.patches) != 1 || len(dispatchSink.patches[7]) != 1 {
		t.Fatalf("dispatch patches = %v, want one, on row 7", dispatchSink.patches)
	}
	var patch harvest.MetricsPatch
	if err := json.Unmarshal(dispatchSink.patches[7][0], &patch); err != nil {
		t.Fatalf("unmarshal the row's patch: %v", err)
	}
	if patch.Tokens.Main.Input+patch.Tokens.Sidechain.Input != 9 {
		t.Errorf("dispatch row's tokens = %+v, want the agent's own input 9", patch.Tokens)
	}
	if patch.Effort != "" {
		t.Errorf("dispatch row's effort = %q, want none from a Claude transcript", patch.Effort)
	}
}

// internal/records restates the unattributed reason strings because it must
// not import this package; a renamed reason would fall through to its verbatim branch.
func TestUnattributedReasonStringsMatchTheLedgersCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ reason, extra, want string }{
		{harvest.ReasonDispatchMetaGaveUpForTest, "", "cost unattributed — dispatch-meta sidecar never arrived"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			reason, _ := json.Marshal(tc.reason)
			out := records.RenderLedger(records.Run{Change: "demo", Dispatches: []records.Dispatch{{
				Seq: 1, Role: "implementer", Model: "opus", StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Metrics: json.RawMessage(`{"unattributed":{"reason":` + string(reason) + tc.extra + `}}`),
			}}})
			if !strings.Contains(out, "- Tokens: "+tc.want+"\n") {
				t.Errorf("reason %q no longer renders %q in the ledger:\n%s", tc.reason, tc.want, out)
			}
		})
	}
}
