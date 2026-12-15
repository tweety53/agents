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

// fakeDispatchWindowSource is the dispatch-grain twin of fakeWindowSource.
type fakeDispatchWindowSource struct {
	bySession map[string][]harvest.DispatchWindow
	err       error
	calls     int
}

func (f *fakeDispatchWindowSource) DispatchWindowsForSession(_ context.Context, sessionID string) ([]harvest.DispatchWindow, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.bySession[sessionID], nil
}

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

// dispatchDeltas attributes records at the dispatch grain.
func dispatchDeltas(t *testing.T, windows []harvest.DispatchWindow, recs []harvest.Record) map[int64]harvest.DispatchDelta {
	t.Helper()
	src := &fakeDispatchWindowSource{bySession: map[string][]harvest.DispatchWindow{mainSessionID: windows}}
	deltas, err := harvest.NewDispatchAttributor(src).Attribute(context.Background(), recs)
	if err != nil {
		t.Fatalf("Attribute: %v", err)
	}
	return deltas
}

func wideWindow(id int64) harvest.Window {
	return harvest.Window{StageRunID: id, SessionID: mainSessionID, StartedAt: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC),
		EndedAt: ptrTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))}
}

func wideDispatchWindow(id int64, agentID string) harvest.DispatchWindow {
	return harvest.DispatchWindow{DispatchID: id, AgentID: agentID, StartedAt: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC),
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

func TestAttributeGapsKeepsOnlyFallbackRecords(t *testing.T) {
	t.Parallel()
	src := &fakeWindowSource{bySession: map[string][]harvest.Window{mainSessionID: {
		gapWindow(t, 1, "10:00:00", "10:01:00", ""), gapWindow(t, 2, "10:05:00", "10:06:00", ""),
	}}}
	deltas, err := harvest.NewAttributor(src).AttributeGaps(context.Background(), []harvest.Record{
		gapRecord(t, "09:59:00", 1), gapRecord(t, "10:00:30", 10), gapRecord(t, "10:03:00", 100), gapRecord(t, "10:05:30", 1000),
	})
	if err != nil {
		t.Fatalf("AttributeGaps: %v", err)
	}
	if got, want := stageInput(deltas), map[int64]int64{1: 100}; !reflect.DeepEqual(got, want) {
		t.Errorf("main input by run = %v, want %v", got, want)
	}
}

// A run swept before its end mark was moved back already counted records
// past it: back-filling them would count twice.
func TestAttributeGapsSkipsRecordsPastAnAbandonedWindow(t *testing.T) {
	t.Parallel()
	for _, abandoned := range []bool{true, false} {
		swept := gapWindow(t, 1, "09:00:00", "10:00:00", "")
		swept.Abandoned = abandoned
		src := &fakeWindowSource{bySession: map[string][]harvest.Window{mainSessionID: {swept, gapWindow(t, 2, "10:00:00", "10:01:00", "")}}}
		deltas, err := harvest.NewAttributor(src).AttributeGaps(context.Background(), []harvest.Record{gapRecord(t, "10:30:00", 100)})
		if err != nil {
			t.Fatalf("AttributeGaps: %v", err)
		}
		want := map[int64]int64{2: 100}
		if abandoned {
			want = map[int64]int64{}
		}
		if got := stageInput(deltas); !reflect.DeepEqual(got, want) {
			t.Errorf("abandoned=%v: main input by run = %v, want %v", abandoned, got, want)
		}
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

func sidechainWindow(t *testing.T, id int64) harvest.DispatchWindow {
	t.Helper()
	// The sidechain fixture's span widened by a minute: it holds every
	// sidechain record and no main-thread one.
	return harvest.DispatchWindow{DispatchID: id, StartedAt: clk(t, "00:04:00"), EndedAt: ptrTime(clk(t, "00:06:00"))}
}

// A dispatch is charged sidechain usage only, even when its window also
// holds every main-thread record.
func TestDispatchWindowAttributesSidechainUsageOnly(t *testing.T) {
	t.Parallel()
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{wideDispatchWindow(77, "")}, bothFixtures(t))
	if tok := deltas[77].Tokens; len(deltas) != 1 || tok.Sidechain != fixtureSide || tok.Main != (harvest.Bucket{}) {
		t.Errorf("deltas = %+v, want only dispatch 77 with the fixture's sidechain bucket and no main", deltas)
	}
	if sig := deltas[77].Signals; len(sig.ServedModels) == 0 {
		t.Errorf("launched signals = %+v, want the sidechain records' served models", sig)
	}
}

func TestInlineDispatchTakesMainThreadUsageOnly(t *testing.T) {
	t.Parallel()
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{wideDispatchWindow(9, harvest.InlineAgentID)}, bothFixtures(t))
	if tok := deltas[9].Tokens; tok.Main != fixtureMain || tok.Sidechain != (harvest.Bucket{}) {
		t.Errorf("tokens = %+v, want the whole main-thread fixture and no sidechain", tok)
	}
	if sig := deltas[9].Signals; len(sig.ServedModels) != 0 || sig.ContextEnd != "" {
		t.Errorf("inline signals = %+v, want none: only sidechain records count as dispatch signals", sig)
	}
}

func TestInlineAndLaunchedWindowsPartitionUsage(t *testing.T) {
	t.Parallel()
	start := mustParse(t, "2026-01-01T00:00:00Z")
	at := start.Add(time.Minute)
	side := opusInput(at, 20)
	side.IsSidechain, side.AgentID = true, "agent-x"
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{
		{DispatchID: 1, AgentID: harvest.InlineAgentID, StartedAt: start},
		{DispatchID: 2, AgentID: "agent-x", StartedAt: start},
	}, []harvest.Record{opusInput(at, 10), side})
	if got := deltas[1].Tokens; got.Main.Input != 10 || got.Sidechain != (harvest.Bucket{}) {
		t.Errorf("inline row tokens = %+v, want main input 10 only", got)
	}
	if got := deltas[2].Tokens; got.Sidechain.Input != 20 || got.Main != (harvest.Bucket{}) {
		t.Errorf("launched row tokens = %+v, want sidechain input 20 only", got)
	}
}

func TestOverlappingInlineWindowsApportionMainThreadUsage(t *testing.T) {
	t.Parallel()
	start := mustParse(t, "2026-01-01T00:00:00Z")
	end := start.Add(10 * time.Minute)
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{
		{DispatchID: 3, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &end},
		{DispatchID: 4, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: &end},
	}, []harvest.Record{opusInput(start.Add(5*time.Minute), 100)})
	for _, id := range []int64{3, 4} {
		if d := deltas[id]; d.Tokens.Main.Input != 50 || d.ApportionedRecords != 1 {
			t.Errorf("dispatch %d = %+v, want main input 50 and one apportioned record", id, d)
		}
	}
}

func TestMainThreadSignalsAreNotCreditedAndSkipTheWindowsQuery(t *testing.T) {
	t.Parallel()
	start := mustParse(t, "2026-01-01T00:00:00Z")
	r := harvest.Record{SessionID: mainSessionID, Timestamp: start.Add(time.Minute), Signal: &harvest.Signal{Kind: harvest.SignalToolUse, ToolName: "Bash"}}
	src := &fakeDispatchWindowSource{bySession: map[string][]harvest.DispatchWindow{
		mainSessionID: {{DispatchID: 5, AgentID: harvest.InlineAgentID, StartedAt: start}},
	}}
	deltas, err := harvest.NewDispatchAttributor(src).Attribute(context.Background(), []harvest.Record{r})
	if err != nil || len(deltas) != 0 || src.calls != 0 {
		t.Errorf("deltas = %+v, err = %v, windows queried %d times, want none and 0", deltas, err, src.calls)
	}
}

func TestInlineWindowMeasuresZeroOnlyOnceTheBatchReadPastIt(t *testing.T) {
	t.Parallel()
	start, end := mustParse(t, "2026-10-26T13:31:27.823Z"), mustParse(t, "2026-10-26T13:37:25.519Z")
	late := mustParse(t, "2026-10-26T13:37:30Z")
	recs := []harvest.Record{
		{SessionID: mainSessionID, Timestamp: mustParse(t, "2026-10-26T13:31:25.743Z"), Model: "claude-opus-5-5", Effort: "low", Usage: harvest.Usage{InputTokens: 3, OutputTokens: 40}},
		{SessionID: mainSessionID, Timestamp: mustParse(t, "2026-10-26T13:37:28.709Z"), Model: "claude-opus-5-5", Effort: "high", Usage: harvest.Usage{InputTokens: 5, OutputTokens: 70}},
	}
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{
		{DispatchID: 5, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: ptrTime(end), Measured: true}, // same span as 6: only Measured excludes it
		{DispatchID: 6, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: ptrTime(end)},
		{DispatchID: 7, AgentID: harvest.InlineAgentID, StartedAt: late, EndedAt: ptrTime(mustParse(t, "2026-10-26T13:40:00Z"))},
		{DispatchID: 8, AgentID: harvest.InlineAgentID, StartedAt: late},
		{DispatchID: 9, AgentID: "agent-x", StartedAt: start, EndedAt: ptrTime(end)},
	}, recs)
	// Zero tokens, but the session's model and effort as of the window's start.
	if d, ok := deltas[6]; !ok || !reflect.DeepEqual(d, harvest.DispatchDelta{ModelVersion: "claude-opus-5-5", Effort: "low"}) {
		t.Errorf("dispatch 6 delta = %+v (present %v), want a zero entry carrying opus-5-5 at low", d, ok)
	}
	for _, id := range []int64{5, 7, 8, 9} { // measured, open and launched windows get none
		if d, ok := deltas[id]; ok {
			t.Errorf("dispatch %d delta = %+v, want no entry", id, d)
		}
	}

	// A window whose records came in an earlier batch is never measured here.
	got := dispatchDeltas(t, []harvest.DispatchWindow{{DispatchID: 6, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: ptrTime(end)}}, recs[1:])
	if _, ok := got[6]; ok {
		t.Errorf("dispatch 6 measured from a batch holding only records past its end: %+v", got[6])
	}
}

func TestInlineWindowCarriesTheSessionsEffort(t *testing.T) {
	t.Parallel()
	start, end := mustParse(t, "2026-10-26T13:00:00Z"), mustParse(t, "2026-10-26T13:10:00Z")
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{
		{DispatchID: 1, AgentID: harvest.InlineAgentID, StartedAt: start, EndedAt: ptrTime(end)},
		{DispatchID: 2, AgentID: "agent-x", StartedAt: start, EndedAt: ptrTime(end)},
	}, []harvest.Record{
		{SessionID: mainSessionID, Timestamp: mustParse(t, "2026-10-26T13:05:00Z"), Model: "claude-opus-5-5", Effort: "medium", Usage: harvest.Usage{OutputTokens: 9}},
		{SessionID: mainSessionID, Timestamp: mustParse(t, "2026-10-26T13:06:00Z"), Model: "claude-sonnet-5-5", Effort: "high", IsSidechain: true, AgentID: "agent-x", Usage: harvest.Usage{OutputTokens: 4}},
	})
	if d := deltas[1]; d.Effort != "medium" || d.ModelVersion != "claude-opus-5-5" {
		t.Errorf("inline delta = %+v, want opus-5-5 at medium", d)
	}
	if d := deltas[2]; d.Effort != "" || d.ModelVersion != "claude-sonnet-5-5" {
		t.Errorf("launched delta = %+v, want its model and no effort", d)
	}
}

// A sidechain record with only its stream-start usage still adds the output
// it recorded; the dispatch keeps the newest record's model whatever the batch order.
func TestDispatchCountsStreamStartOutputAndKeepsNewestModel(t *testing.T) {
	t.Parallel()
	at := mustParse(t, "2026-01-01T00:00:05Z")
	mk := func(ts time.Time, model string, u harvest.Usage) harvest.Record {
		return harvest.Record{Timestamp: ts, SessionID: mainSessionID, IsSidechain: true, Model: model, Usage: u}
	}
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{{DispatchID: 5, StartedAt: at.Add(-5 * time.Second), EndedAt: ptrTime(at.Add(4 * time.Second))}}, []harvest.Record{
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

// The dispatch pass reads the batch without changing what the stage pass records.
func TestDispatchAttributionLeavesStageAttributionUnchanged(t *testing.T) {
	t.Parallel()
	recs := bothFixtures(t)
	stage := harvest.NewAttributor(&fakeWindowSource{bySession: map[string][]harvest.Window{mainSessionID: {wideWindow(9)}}})
	before, err := stage.Attribute(context.Background(), recs)
	if err != nil {
		t.Fatalf("stage Attribute: %v", err)
	}
	dispatchDeltas(t, []harvest.DispatchWindow{sidechainWindow(t, 77)}, recs)
	after, err := stage.Attribute(context.Background(), recs)
	if err != nil {
		t.Fatalf("stage Attribute: %v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("stage deltas changed after the dispatch pass:\nbefore = %+v\nafter  = %+v", before, after)
	}
}

func TestDispatchWindowIntervalIsHalfOpenAndOutsideIsNotAttributed(t *testing.T) {
	t.Parallel()
	if deltas := dispatchDeltas(t, []harvest.DispatchWindow{{DispatchID: 12, StartedAt: mustParse(t, "2020-01-01T00:00:00Z"),
		EndedAt: ptrTime(mustParse(t, "2020-01-01T00:00:01Z"))}}, sidechainRecords(t)); len(deltas) != 0 {
		t.Fatalf("deltas = %v, want empty: every record falls outside the one window", deltas)
	}
	seam := mustParse(t, "2026-01-01T00:05:01.5Z")
	first := harvest.DispatchWindow{DispatchID: 1, StartedAt: mustParse(t, "2026-01-01T00:05:00Z"), EndedAt: ptrTime(seam)}
	second := harvest.DispatchWindow{DispatchID: 2, StartedAt: seam, EndedAt: ptrTime(mustParse(t, "2026-01-01T00:06:00Z"))}
	for _, order := range [][]harvest.DispatchWindow{{first, second}, {second, first}} {
		deltas := dispatchDeltas(t, order, sidechainRecords(t))
		// Only the fixture's first record precedes the seam.
		if got1, got2 := deltas[1].Tokens.Sidechain, deltas[2].Tokens.Sidechain; got1.Output != 30 || got1.CacheCreation != 20000 || got2.Output != 95 || got2.CacheCreation != 15348 {
			t.Errorf("order %v: dispatch 1 = %+v, dispatch 2 = %+v, want the seam record on dispatch 2", dispatchIDs(order), got1, got2)
		}
	}
}

// ---- agent identity and apportionment ----

func panelWindow(t *testing.T, dispatchID int64, agentID string, startedAt string) harvest.DispatchWindow {
	t.Helper()
	return harvest.DispatchWindow{DispatchID: dispatchID, AgentID: agentID, StartedAt: mustParse(t, startedAt), EndedAt: ptrTime(clk(t, "00:11:00"))}
}

func sidechainRecord(t *testing.T, agentID string, at string, input int64) harvest.Record {
	t.Helper()
	r := opusInput(mustParse(t, at), input)
	r.IsSidechain, r.AgentID = true, agentID
	return r
}

func dispatchIDs(windows []harvest.DispatchWindow) []int64 {
	out := make([]int64, len(windows))
	for i, w := range windows {
		out[i] = w.DispatchID
	}
	return out
}

// permuteWindows returns every ordering of in (Heap's algorithm).
func permuteWindows(in []harvest.DispatchWindow) [][]harvest.DispatchWindow {
	var out [][]harvest.DispatchWindow
	cur := append([]harvest.DispatchWindow(nil), in...)
	var generate func(k int)
	generate = func(k int) {
		if k == 1 {
			out = append(out, append([]harvest.DispatchWindow(nil), cur...))
			return
		}
		for i := range k {
			generate(k - 1)
			if k%2 == 0 {
				cur[i], cur[k-1] = cur[k-1], cur[i]
			} else {
				cur[0], cur[k-1] = cur[k-1], cur[0]
			}
		}
	}
	generate(len(cur))
	return out
}

// dw is a dispatch window on 2026-01-01; to "" means still open.
func dw(t *testing.T, id int64, agent, from, to string) harvest.DispatchWindow {
	t.Helper()
	w := harvest.DispatchWindow{DispatchID: id, AgentID: agent, StartedAt: clk(t, from)}
	if to != "" {
		w.EndedAt = ptrTime(clk(t, to))
	}
	return w
}

// Each case is attributed under every window order: the answer may not
// depend on the order the store lists the rows in.
func TestDispatchAttributionByAgentIdentityAndInterval(t *testing.T) {
	t.Parallel()
	rec := func(agent, clock string, input int64) []harvest.Record {
		return []harvest.Record{sidechainRecord(t, agent, "2026-01-01T"+clock+"Z", input)}
	}
	for _, tc := range []struct {
		name       string
		windows    []harvest.DispatchWindow
		recs       []harvest.Record
		want       map[int64]int64 // sidechain input by dispatch (zero entries omitted)
		apportions bool            // every dispatch in want received one apportioned share
	}{
		{"concurrent slots are separated by agent id",
			[]harvest.DispatchWindow{panelWindow(t, 1, "slot-a", "2026-01-01T00:10:00Z"), panelWindow(t, 2, "slot-b", "2026-01-01T00:10:00.5Z")},
			append(rec("slot-a", "00:10:30", 5), rec("slot-b", "00:10:31", 9)...), map[int64]int64{1: 5, 2: 9}, false},
		{"an agent id matching no dispatch falls back to the interval",
			[]harvest.DispatchWindow{dw(t, 1, "slot-a", "00:10:00", "00:10:15"), dw(t, 2, "slot-b", "00:10:15", "00:11:00")},
			rec("nobody", "00:10:30", 7), map[int64]int64{2: 7}, false},
		{"an absent agent id never matches a dispatch with none",
			[]harvest.DispatchWindow{dw(t, 1, "", "00:10:00", "00:10:15"), dw(t, 2, "slot-b", "00:10:15", "00:11:00")},
			rec("", "00:10:30", 4), map[int64]int64{2: 4}, false},
		{"a dispatch with no agent id still receives records by interval",
			[]harvest.DispatchWindow{dw(t, 1, "slot-a", "00:10:00", "00:10:15"), dw(t, 2, "", "00:10:15", "00:11:00")},
			rec("unrelated", "00:10:30", 6), map[int64]int64{2: 6}, false},
		{"identity beats interval",
			[]harvest.DispatchWindow{dw(t, 1, "agent-one", "10:00:00", "10:05:00")},
			rec("agent-one", "10:07:00", 42), map[int64]int64{1: 42}, false},
		{"a lone containing window attributes with no agent id on either side",
			[]harvest.DispatchWindow{dw(t, 31, "", "00:10:00", "00:11:00")},
			rec("", "00:10:30", 9), map[int64]int64{31: 9}, false},
		{"a shared agent id is narrowed to the window containing the record",
			[]harvest.DispatchWindow{dw(t, 41, "a1", "00:10:00", "00:11:00"), dw(t, 42, "a1", "00:20:00", "00:21:00")},
			rec("a1", "00:20:30", 5), map[int64]int64{42: 5}, false},
		{"a shared agent id outside both windows splits the odd token to the lower id",
			[]harvest.DispatchWindow{dw(t, 41, "a1", "00:10:00", "00:11:00"), dw(t, 42, "a1", "00:20:00", "00:21:00")},
			rec("a1", "00:15:00", 5), map[int64]int64{41: 3, 42: 2}, true},
		{"an ambiguous record splits pro rata by duration",
			[]harvest.DispatchWindow{dw(t, 1, "agent-one", "00:10:00", "00:11:00"), dw(t, 2, "agent-one", "00:10:00", "00:13:00")},
			rec("agent-one", "00:10:30", 8), map[int64]int64{1: 2, 2: 6}, true},
		{"zero-duration candidates split equally",
			[]harvest.DispatchWindow{dw(t, 31, "a1", "00:10:00", "00:10:00"), dw(t, 32, "a1", "00:10:00", "00:10:00")},
			rec("a1", "00:15:00", 4), map[int64]int64{31: 2, 32: 2}, true},
		{"an open window weights only what it has already covered",
			[]harvest.DispatchWindow{dw(t, 41, "a1", "00:10:00", "00:11:00"), dw(t, 42, "a1", "00:10:00", "")},
			rec("a1", "00:10:30", 9), map[int64]int64{41: 6, 42: 3}, true},
		{"the remainder spreads one unit per largest share across three",
			[]harvest.DispatchWindow{dw(t, 51, "", "00:10:00", "00:11:00"), dw(t, 52, "", "00:10:00", "00:11:00"), dw(t, 53, "", "00:10:00", "00:11:00")},
			rec("", "00:10:30", 5), map[int64]int64{51: 2, 52: 2, 53: 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, order := range permuteWindows(tc.windows) {
				deltas := dispatchDeltas(t, order, tc.recs)
				got := inputByRun(deltas, func(d harvest.DispatchDelta) int64 { return d.Tokens.Sidechain.Input })
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("order %v: sidechain input = %v, want %v", dispatchIDs(order), got, tc.want)
				}
				var wantShares int64
				if tc.apportions {
					wantShares = 1
				}
				for id := range tc.want {
					if got := deltas[id].ApportionedRecords; got != wantShares {
						t.Errorf("order %v: dispatch %d apportioned records = %d, want %d", dispatchIDs(order), id, got, wantShares)
					}
				}
			}
		})
	}
}

func TestApportionmentConservesEveryTokenKind(t *testing.T) {
	t.Parallel()
	r := harvest.Record{Timestamp: clk(t, "00:10:30"), SessionID: mainSessionID, IsSidechain: true, Usage: harvest.Usage{InputTokens: 5, OutputTokens: 7}}
	deltas := dispatchDeltas(t, []harvest.DispatchWindow{dw(t, 21, "", "00:10:00", "00:11:00"), dw(t, 22, "", "00:10:00", "00:11:00")}, []harvest.Record{r})
	a, b := deltas[21].Tokens.Sidechain, deltas[22].Tokens.Sidechain
	if a.Input+b.Input != 5 || a.Output+b.Output != 7 {
		t.Errorf("shares = %+v and %+v, want input 5 and output 7 conserved", a, b)
	}
}

func TestSplitInt64LargestRemainderSpreads(t *testing.T) {
	t.Parallel()
	if got := harvest.SplitInt64ForTest(5, []float64{1, 1, 1}); !reflect.DeepEqual(got, []int64{2, 2, 1}) {
		t.Errorf("split(5, [1 1 1]) = %v, want [2 2 1]", got)
	}
	if got := harvest.SplitInt64ForTest(100, []float64{1, 2, 3.3}); !reflect.DeepEqual(got, []int64{16, 32, 52}) {
		t.Errorf("split(100, [1 2 3.3]) = %v, want [16 32 52]", got)
	}
}

func TestBestDispatchWindowSplitsAResumedAgentByTime(t *testing.T) {
	t.Parallel()
	t0 := mustParse(t, "2026-11-14T12:00:00Z")
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	e1, e2 := at(10), at(14)
	windows := []harvest.DispatchWindow{
		{DispatchID: 1, AgentID: "a1", StartedAt: t0, EndedAt: &e1},
		{DispatchID: 2, AgentID: "a1", StartedAt: at(12), EndedAt: &e2},
	}
	for _, tc := range []struct {
		m    int
		want int64
	}{{13, 2}, {5, 1}} {
		if w, ok, _ := harvest.BestDispatchWindow(windows, "a1", at(tc.m)); !ok || w.DispatchID != tc.want {
			t.Errorf("record at t0+%dm: window %d ok=%v, want %d", tc.m, w.DispatchID, ok, tc.want)
		}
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
// file's agentId resolves to, never entering the session-keyed window
// inference (which holds no windows here: a merge on row 7 proves the route).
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

func TestAgentFileModelVersions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "-proj", "session-1", "subagents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(id, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "agent-"+id+".jsonl"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("abc", agentLine("2026-01-01T00:00:00Z", "s1", "abc", "claude-opus-5")+agentLine("2026-01-01T00:00:01Z", "s1", "abc", "claude-opus-5-5"))
	write("def", agentLine("2026-01-01T00:00:00Z", "s1", "def", ""))

	// The dispatch patch carries the newest line's model, and no key when none names one.
	for id, want := range map[string]any{"abc": "claude-opus-5-5", "def": nil} {
		raw, err := harvest.AgentFileDispatchPatch(filepath.Join(dir, "agent-"+id+".jsonl"))
		if err != nil {
			t.Fatalf("AgentFileDispatchPatch(%s): %v", id, err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if m["modelVersion"] != want {
			t.Errorf("%s modelVersion = %v, want %v", id, m["modelVersion"], want)
		}
	}

	// The backfill lookup leaves out an agent naming no model, skips an
	// unreadable subdirectory and errors on a missing root.
	locked := filepath.Join(root, "-locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if got, err := harvest.AgentModelVersions(root); err != nil || fmt.Sprint(got) != "map[abc:claude-opus-5-5]" {
		t.Errorf("AgentModelVersions = %v, %v; want map[abc:claude-opus-5-5], nil", got, err)
	}
	if _, err := harvest.AgentModelVersions(filepath.Join(root, "missing")); err == nil {
		t.Error("AgentModelVersions(missing root) = nil error, want one")
	}
}

// internal/records restates the unattributed reason strings because it must
// not import this package; a renamed reason would fall through to its verbatim branch.
func TestUnattributedReasonStringsMatchTheLedgersCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ reason, extra, want string }{
		{harvest.ReasonSessionNeverBoundForTest, "", "cost unattributed — session never bound"},
		{harvest.ReasonSessionAmbiguousForTest, `,"candidates":2`, "cost unattributed — the session token matched 2 sessions"},
		{harvest.ReasonSettleDroppedForTest, "", "cost unattributed — settle candidates overflowed"},
		{harvest.ReasonStampPairingDroppedForTest, "", "cost unattributed — launch pairing overflowed"},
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
