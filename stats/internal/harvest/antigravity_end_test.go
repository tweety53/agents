package harvest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
)

// agEndDeps records every end and reopen the watcher makes, in order.
type agEndDeps struct {
	harvest.NoDeps
	stamped  bool
	windows  int // rows the agent holds once stamped; 0 means 1
	open     []string
	failEnds int
	ends     map[string]time.Time
	events   []string
}

func (d *agEndDeps) StampSessionDispatchAgent(context.Context, string, string, string) (bool, error) {
	d.stamped = true
	return true, nil
}

func (d *agEndDeps) DispatchWindowsForAgent(_ context.Context, agentID string) ([]harvest.DispatchWindow, error) {
	if !d.stamped {
		return nil, nil
	}
	out := []harvest.DispatchWindow{{DispatchID: 9, AgentID: agentID, StartedAt: time.Date(2026, 12, 20, 21, 20, 56, 0, time.UTC)}}
	for i := 1; i < d.windows; i++ {
		out = append(out, harvest.DispatchWindow{DispatchID: int64(9 + i), AgentID: agentID, StartedAt: out[0].StartedAt.Add(time.Duration(i) * time.Second)})
	}
	return out, nil
}

func (d *agEndDeps) EndAgentDispatch(_ context.Context, agentID string, endedAt time.Time) (bool, error) {
	if d.failEnds > 0 {
		d.failEnds--
		return false, errors.New("fake: end unavailable")
	}
	d.ends[agentID] = endedAt
	d.events = append(d.events, "end "+endedAt.Format(time.RFC3339))
	return true, nil
}

func (d *agEndDeps) ReopenAgentDispatch(_ context.Context, agentID string, at time.Time) (bool, error) {
	delete(d.ends, agentID)
	d.events = append(d.events, "reopen "+at.Format(time.RFC3339))
	return true, nil
}

func (d *agEndDeps) OpenAgentDispatchIDs(_ context.Context, after string, _ int) ([]string, error) {
	if after != "" {
		return nil, nil
	}
	return d.open, nil
}

const (
	agEndParentID = "022ec15f-8934-4189-ab82-e699bd250eeb"
	agEndChildID  = "1a4a3dee-fecb-42a2-9f8a-874a8291e6a0"
	agEndWorking  = `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:21:00Z","model":"gemini-4-neon-medium","input_tokens":5,"output_tokens":1,"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"ls\""}}]}` + "\n"
	agEndFinal    = `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:25:30Z","model":"gemini-4-neon-medium","input_tokens":5,"output_tokens":1,"content":"Findings sent to parent."}` + "\n"
)

// agEndChildOpen is the child's first line: the delegated prompt, naming
// its key.
const agEndChildOpen = `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","created_at":"2026-12-20T21:20:57Z","content":"[Message] content=Role: explorer\nKey: explore-1\n"}` + "\n"

// agEndParentLaunch is a parent transcript launching agEndChildID under key explore-1.
const agEndParentLaunch = `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-20T21:20:50Z","model":"gemini-4-neon-medium","input_tokens":1,"output_tokens":1,"tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"\"Key: explore-1\\n\""}}]}` + "\n" +
	`{"step_index":2,"source":"MODEL","type":"GENERIC","created_at":"2026-12-20T21:20:56Z","content":"Created the following subagent:\n{\n  \"conversationId\": \"` + agEndChildID + `\"\n}"}` + "\n"

func writeAgTranscript(t *testing.T, root, id, body string) string {
	t.Helper()
	dir := filepath.Join(root, id, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestAntigravityChildFinalResponseEndsItsDispatch pins that an Antigravity
// subagent's row closes when its transcript records a final model response
// (a PLANNER_RESPONSE carrying no tool call), at that response's time:
// Antigravity has no SubagentStop hook, so nothing else ever ends the row.
func TestAntigravityChildFinalResponseEndsItsDispatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking)
	deps := &agEndDeps{stamped: true, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if len(deps.ends) != 0 {
		t.Fatalf("ends while the child still calls tools = %v, want none", deps.ends)
	}

	if err := os.WriteFile(child, []byte(agEndWorking+agEndFinal), 0o644); err != nil {
		t.Fatal(err)
	}
	runCycles(t, w, 1)
	want := time.Date(2026, 12, 20, 21, 25, 30, 0, time.UTC)
	if got, ok := deps.ends[agEndChildID]; !ok || !got.Equal(want) {
		t.Fatalf("ends = %v, want %s at %s", deps.ends, agEndChildID, want)
	}
}

// TestAntigravityResumedChildDoesNotEnd pins that a final response followed
// by a new turn (a parent message, then more tool work) leaves the row open.
func TestAntigravityResumedChildDoesNotEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	resume := `{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T21:26:00Z","content":"one more"}` + "\n" +
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:26:05Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"ls\""}}]}` + "\n"
	writeAgTranscript(t, root, agEndChildID, agEndWorking+agEndFinal+resume)
	deps := &agEndDeps{stamped: true, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if len(deps.ends) != 0 {
		t.Fatalf("ends = %v, want none while a new turn is open", deps.ends)
	}
}

// TestAntigravityLateStampEndsAFinishedChild pins that a child harvested to
// its final response before its row carried the child's id is ended once
// the parent's launch stamps it: the bytes holding the end are past the
// committed offset and never read again.
func TestAntigravityLateStampEndsAFinishedChild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeAgTranscript(t, root, agEndChildID, agEndChildOpen+agEndWorking+agEndFinal)
	deps := &agEndDeps{ends: map[string]time.Time{}}
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	delete(deps.ends, agEndChildID)

	writeAgTranscript(t, root, agEndParentID, agEndParentLaunch)
	runCycles(t, w, 1)
	want := time.Date(2026, 12, 20, 21, 25, 30, 0, time.UTC)
	if got, ok := deps.ends[agEndChildID]; !ok || !got.Equal(want) {
		t.Fatalf("ends = %v, want %s at %s", deps.ends, agEndChildID, want)
	}
}

// TestAntigravityWakeAfterFinalResponseReopensThenExtends pins that a final
// response is not the last word: a child waiting on a background task
// writes one, then a system message wakes it in a later batch. The row
// reopens at the wake and ends again at the next final response.
func TestAntigravityWakeAfterFinalResponseReopensThenExtends(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking+agEndFinal)
	deps := &agEndDeps{stamped: true, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)

	wake := `{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-20T21:39:00Z","content":"task done"}` + "\n" +
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:40:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"ls\""}}]}` + "\n"
	if err := os.WriteFile(child, []byte(agEndWorking+agEndFinal+wake), 0o644); err != nil {
		t.Fatal(err)
	}
	runCycles(t, w, 1)
	if _, ok := deps.ends[agEndChildID]; ok {
		t.Fatalf("events = %v, want the row reopened by the wake", deps.events)
	}

	final2 := `{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:41:00Z","content":"Done."}` + "\n"
	if err := os.WriteFile(child, []byte(agEndWorking+agEndFinal+wake+final2), 0o644); err != nil {
		t.Fatal(err)
	}
	runCycles(t, w, 1)
	want := []string{"end 2026-12-20T21:25:30Z", "reopen 2026-12-20T21:40:00Z", "end 2026-12-20T21:41:00Z"}
	if !slices.Equal(deps.events, want) {
		t.Fatalf("events = %v, want %v", deps.events, want)
	}
}

// TestAntigravitySweepEndsAnAlreadyHarvestedChildAndRetries pins that a row
// whose child's final response was harvested before ends were (its offset
// already past it), or whose end write failed, is ended by the sweep, which
// retries a failure the next cycle and leaves an unchanged file alone after.
func TestAntigravitySweepEndsAnAlreadyHarvestedChildAndRetries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking+agEndFinal)
	sink := newFakeHarvestSink()
	sink.offsets[child] = int64(len(agEndWorking + agEndFinal))
	deps := &agEndDeps{open: []string{agEndChildID, "not-an-antigravity-agent"}, failEnds: 1, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if len(deps.ends) != 0 {
		t.Fatalf("ends after a failed write = %v, want none", deps.ends)
	}
	runCycles(t, w, 2)
	want := time.Date(2026, 12, 20, 21, 25, 30, 0, time.UTC)
	if got, ok := deps.ends[agEndChildID]; !ok || !got.Equal(want) {
		t.Fatalf("ends = %v, want %s at %s", deps.ends, agEndChildID, want)
	}
	if len(deps.events) != 1 {
		t.Errorf("events = %v, want one end: an unchanged transcript is not swept again", deps.events)
	}
}

// TestAntigravityLateStampEndsAResumedAgent pins that the late-stamp end is
// not gated on the agent holding a sole row: ending never double-counts.
func TestAntigravityLateStampEndsAResumedAgent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeAgTranscript(t, root, agEndChildID, agEndChildOpen+agEndWorking+agEndFinal)
	deps := &agEndDeps{windows: 2, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	delete(deps.ends, agEndChildID)

	writeAgTranscript(t, root, agEndParentID, agEndParentLaunch)
	runCycles(t, w, 1)
	if _, ok := deps.ends[agEndChildID]; !ok {
		t.Fatalf("ends = %v, want %s ended at its stamp", deps.ends, agEndChildID)
	}
}

// TestAntigravityBareWakeKeepsTheEnd pins that a system or user message
// that wakes no model step leaves the row ended: only a model step reopens.
func TestAntigravityBareWakeKeepsTheEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	wake := `{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-20T21:39:00Z","content":"task done"}` + "\n"
	writeAgTranscript(t, root, agEndChildID, agEndWorking+agEndFinal+wake)
	deps := &agEndDeps{stamped: true, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if !slices.Equal(deps.events, []string{"end 2026-12-20T21:25:30Z"}) {
		t.Fatalf("events = %v, want only the end", deps.events)
	}
}

// TestAntigravitySweepReadsAFinalLineLongerThanItsTail pins that the sweep
// reads back to a final response whose line outgrows its tail window.
func TestAntigravitySweepReadsAFinalLineLongerThanItsTail(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	long := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:25:30Z","content":"` + strings.Repeat("x", 200<<10) + `"}` + "\n"
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking+long)
	sink := newFakeHarvestSink()
	sink.offsets[child] = int64(len(agEndWorking + long))
	deps := &agEndDeps{open: []string{agEndChildID}, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 1)
	if _, ok := deps.ends[agEndChildID]; !ok {
		t.Fatalf("ends = %v, want %s ended from its long final line", deps.ends, agEndChildID)
	}
}

// pagedOpenDeps lists open agent ids in id order, a page after a cursor,
// as the store does; every listed id is open and nothing ends but the child.
type pagedOpenDeps struct {
	agEndDeps
	all []string
}

func (d *pagedOpenDeps) OpenAgentDispatchIDs(_ context.Context, after string, limit int) ([]string, error) {
	var out []string
	for _, id := range d.all {
		if id > after && len(out) < limit {
			out = append(out, id)
		}
	}
	return out, nil
}

// TestAntigravitySweepReachesPastRowsThatCannotEnd pins that more stuck rows
// than one sweep's slots -- transcript missing, or never finishing -- cannot
// starve a newer endable row: the sweep rotates through every open agent.
func TestAntigravitySweepReachesPastRowsThatCannotEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var all []string
	for i := range 250 {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		all = append(all, id)
		if i%2 == 0 {
			writeAgTranscript(t, root, id, agEndWorking) // never finishes
		}
	}
	all = append(all, agEndChildID)
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking+agEndFinal)
	sink := newFakeHarvestSink()
	sink.offsets[child] = int64(len(agEndWorking + agEndFinal))
	for _, id := range all[:250:250] {
		if p := filepath.Join(root, id, ".system_generated", "logs", "transcript.jsonl"); fileExists(p) {
			sink.offsets[p] = int64(len(agEndWorking))
		}
	}
	deps := &pagedOpenDeps{agEndDeps: agEndDeps{ends: map[string]time.Time{}}, all: all}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 3)
	if _, ok := deps.ends[agEndChildID]; !ok {
		t.Fatalf("ends = %v, want %s ended once the sweep reaches it", deps.ends, agEndChildID)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestAntigravitySweepGivesUpOnALastLinePastTheCap pins that the sweep's
// tail read stops at its cap: a last line longer than it ends nothing and
// the sweep moves on rather than reading the whole file.
func TestAntigravitySweepGivesUpOnALastLinePastTheCap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	huge := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T21:25:30Z","content":"` + strings.Repeat("x", 9<<20) + `"}` + "\n"
	child := writeAgTranscript(t, root, agEndChildID, agEndWorking+huge)
	sink := newFakeHarvestSink()
	sink.offsets[child] = int64(len(agEndWorking + huge))
	deps := &agEndDeps{open: []string{agEndChildID}, ends: map[string]time.Time{}}
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), deps, nil)
	runCycles(t, w, 2)
	if len(deps.ends) != 0 {
		t.Fatalf("ends = %v, want none past the tail cap", deps.ends)
	}
}
