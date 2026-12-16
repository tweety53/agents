//go:build integration

// Real-store end-to-end test: a Watcher wired to a real *store.Store as
// harvest.HarvestSink, harvest.WindowSource (via a local adapter mirroring
// cmd/flowd/main.go's storeWindowSource) and harvest.Pricer, driven over a
// transcript. A test here skips cleanly, with a clear message, when the
// flow-postgres stack is not reachable.
package harvest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/storetest"
)

// TestHarvestEndToEnd is the package's one integration test: each case
// drives a real Watcher over a transcript into a real *store.Store.
func TestHarvestEndToEnd(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(*testing.T){
		"BurstMarkedSessionCostsItsWholeSpan": testBurstMarkedSessionCostsItsWholeSpan,
	} {
		t.Run(name, run)
	}
}

// --- real-store test support, mirroring internal/store/testsupport_test.go ---

// TestMain drops the package's template database once every test has run.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// newEndToEndStore opens a store on a throwaway, migrated database -- a copy of
// the package's one migrated template (internal/storetest) -- and registers
// its Close and the database's drop as test cleanup, then seeds pricing the
// way cmd/flowd does at startup. It skips cleanly when the stack is not
// reachable.
func newEndToEndStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.NewStore(t)

	if err := st.SeedPricing(context.Background()); err != nil {
		t.Fatalf("seed pricing: %v", err)
	}
	return st
}

// e2eWindowSource adapts *store.Store to harvest.WindowSource, exactly as
// cmd/flowd/main.go's own storeWindowSource does -- duplicated here
// rather than exported, since that type is unexported in package main and
// this is the one other place a real Watcher is wired against a real
// store in this repository.
type e2eWindowSource struct{ st *store.Store }

func (s e2eWindowSource) WindowsForSession(ctx context.Context, sessionID string) ([]harvest.Window, error) {
	runs, _, err := s.st.QueryStageRuns(ctx, store.StageRunFilter{SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	changeIDs := make([]int64, 0, len(runs))
	for _, r := range runs {
		if r.ChangeID != 0 {
			changeIDs = append(changeIDs, r.ChangeID)
		}
	}
	finished, err := s.st.FinishedAtByChange(ctx, changeIDs)
	if err != nil {
		return nil, err
	}
	windows := make([]harvest.Window, 0, len(runs))
	for _, r := range runs {
		w := harvest.Window{
			StageRunID: r.ID,
			Attempt:    r.Attempt,
			SessionID:  sessionID,
			StartedAt:  r.StartedAt,
			EndedAt:    r.EndedAt,
			Abandoned:  r.Outcome != nil && *r.Outcome == "abandoned",
		}
		if at, ok := finished[r.ChangeID]; ok {
			w.ChangeFinishedAt = &at
		}
		windows = append(windows, w)
	}
	return windows, nil
}

var _ harvest.WindowSource = e2eWindowSource{}

// --- the synthetic transcript, built from a mirrored wire shape rather than by hand ---
//
// internal/harvest/transcript.go's own rawLine/rawMessage/rawContentBlock/
// rawBashInput/rawUsage are the real decode shape -- but they are
// unexported (deliberately: that package only ever reads this format, per
// its own package doc), and this file lives in package harvest_test, so
// they cannot be marshalled directly. wireLine and its nested types below
// mirror those unexported types field-for-field and tag-for-tag, so a
// transcript line is still produced by marshalling a Go value rather than
// hand-assembling a JSON string. Field names were checked against two
// independent sources on 2026-08-14, not assumed: (1)
// internal/harvest/transcript.go's own rawLine et al., and (2) a live
// session transcript
// (~/.claude/projects/-Users-tweety53-Projects-agents/82be9370-fe07-40fc-8f38-f50720db3bfd.jsonl,
// read-only, content not copied) -- confirming "sessionId", "isSidechain",
// message.usage's "cache_creation.ephemeral_5m_input_tokens" /
// "ephemeral_1h_input_tokens", "output_tokens_details.thinking_tokens",
// and the Bash tool_use block's "input.command" all appear exactly as
// transcript.go decodes them. This is the one place in this test file
// that builds transcript JSON at all; every other assertion is against
// real Go values the store and the harvester themselves produced.
type wireLine struct {
	Type        string       `json:"type"`
	Timestamp   string       `json:"timestamp"`
	SessionID   string       `json:"sessionId"`
	IsSidechain bool         `json:"isSidechain"`
	Message     *wireMessage `json:"message"`
}

type wireMessage struct {
	Model string     `json:"model"`
	Usage *wireUsage `json:"usage,omitempty"`
}

type wireUsage struct {
	InputTokens          int64 `json:"input_tokens"`
	CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
	OutputTokens         int64 `json:"output_tokens"`
}

// marshalLine marshals l and appends the trailing newline every JSONL
// record needs -- SplitCompleteLines (transcript.go) only ever treats a
// newline-terminated span as "complete".
func marshalLine(t *testing.T, l wireLine) []byte {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatalf("marshal transcript line: %v", err)
	}
	return append(b, '\n')
}

// writeLines writes every line to path, creating parent directories as
// needed, appending rather than truncating when the file already exists
// -- a real transcript is append-only, and TestMarkedStageBindsToRealSessionEndToEnd
// relies on that shape when it appends a second batch mid-test.
func writeLines(t *testing.T, path string, lines ...[]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.Write(l); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
}

// burstChange puts an in-progress change named name in a fresh project and
// opens one stage run per stage on sessionID, each closed half a second
// after its start -- the milliseconds-long windows a /flow-fast run's
// after-the-work marks leave. It returns the runs' ids in stage order.
func burstChange(t *testing.T, st *store.Store, name, sessionID string, starts map[string]time.Time, stages ...string) []int64 {
	t.Helper()
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-e2e-burst-%d", time.Now().UnixNano())
	if err := st.PutChange(ctx, store.Change{
		ProjectKey:       projectKey,
		MainCheckoutPath: "/Users/tweety53/Projects/" + projectKey,
		Name:             name,
		State:            store.StateInProgress,
		UpdatedAt:        time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC),
		UpdatedBy:        "flow-fast",
	}); err != nil {
		t.Fatalf("PutChange: %v", err)
	}
	ids := make([]int64, 0, len(stages))
	for _, stage := range stages {
		sid := sessionID
		run, err := st.BeginStage(ctx, store.BeginStageInput{
			ProjectKey: projectKey,
			ChangeName: name,
			Harness:    "claude-code",
			SessionID:  &sid,
			Command:    "/flow-fast",
			Stage:      stage,
			StartedAt:  starts[stage],
		})
		if err != nil {
			t.Fatalf("BeginStage %s: %v", stage, err)
		}
		if err := st.EndStage(ctx, run.ID, starts[stage].Add(500*time.Millisecond), "ok"); err != nil {
			t.Fatalf("EndStage %s: %v", stage, err)
		}
		ids = append(ids, run.ID)
	}
	return ids
}

// usageLine is one main-thread assistant line of sessionID at ts carrying
// input input tokens and one output token.
func usageLine(t *testing.T, sessionID string, ts time.Time, input int64) []byte {
	t.Helper()
	return marshalLine(t, wireLine{
		Type:      "assistant",
		Timestamp: ts.Format(time.RFC3339Nano),
		SessionID: sessionID,
		Message:   &wireMessage{Model: "claude-opus-5", Usage: &wireUsage{InputTokens: input, OutputTokens: 1}},
	})
}

// mainTokens reads stage run id's metrics.tokens.main input and output.
func mainTokens(t *testing.T, st *store.Store, id int64) (input, output float64) {
	t.Helper()
	run, err := st.GetStageRun(context.Background(), id)
	if err != nil {
		t.Fatalf("GetStageRun %d: %v", id, err)
	}
	if len(run.Metrics) == 0 {
		return 0, 0
	}
	var bag struct {
		Tokens struct {
			Main struct {
				Input  float64 `json:"input"`
				Output float64 `json:"output"`
			} `json:"main"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(run.Metrics, &bag); err != nil {
		t.Fatalf("unmarshal metrics %s: %v", run.Metrics, err)
	}
	return bag.Tokens.Main.Input, bag.Tokens.Main.Output
}

// testBurstMarkedSessionCostsItsWholeSpan is decision
// gap-spend-to-last-begun-stage end to end: a /flow-fast run marks its three
// stages in bursts, each window under a second, while its spend falls between
// them. One RunOnce over a real store records every line from the first mark
// on against some run, and nothing for the line before it.
func testBurstMarkedSessionCostsItsWholeSpan(t *testing.T) {
	t.Parallel()
	st := newEndToEndStore(t)
	ctx := context.Background()
	const sessionID = "session-e2e-burst"
	base := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	starts := map[string]time.Time{
		"fast.plan":      base,
		"fast.implement": base.Add(time.Minute),
		"fast.land":      base.Add(2 * time.Minute),
	}
	ids := burstChange(t, st, "kan-burst", sessionID, starts, "fast.plan", "fast.implement", "fast.land")

	dir := t.TempDir()
	writeLines(t, filepath.Join(dir, "session.jsonl"),
		usageLine(t, sessionID, base.Add(-time.Minute), 1000), // before the first mark: nobody's
		usageLine(t, sessionID, base.Add(200*time.Millisecond), 1),
		usageLine(t, sessionID, base.Add(10*time.Second), 10),
		usageLine(t, sessionID, base.Add(70*time.Second), 100),
		usageLine(t, sessionID, base.Add(130*time.Second), 300),
	)

	w := harvest.NewWatcher([]harvest.Source{harvest.NewClaudeSource(dir)}, st, harvest.NewAttributor(e2eWindowSource{st}), st, nil)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	var input, output float64
	for _, id := range ids {
		in, out := mainTokens(t, st, id)
		input += in
		output += out
	}
	if input != 1+10+100+300 || output != 4 {
		t.Errorf("summed main tokens = input %v output %v, want input 411 output 4 -- every line from the first mark on, none before it", input, output)
	}
}
