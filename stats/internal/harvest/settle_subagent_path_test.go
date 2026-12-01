package harvest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
)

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
