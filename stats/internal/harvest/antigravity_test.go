package harvest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tweety53/agents/stats/internal/harvest"
)

func TestReadNewAntigravityRecordsParsesUsageEffortAndCommands(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sid := "1c98b1c6-1f9e-4a62-bb54-47358db6b520"
	logsDir := filepath.Join(root, sid, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(logsDir, "transcript.jsonl")
	body := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-02T21:49:23Z","content":"hi"}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-02T21:49:24Z","model":"gemini-4-neon-medium","input_tokens":1200,"cache_read_tokens":500,"output_tokens":80,"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"flow stage begin -command /flow -stage flow.plan demo\""}}]}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"GENERIC","created_at":"2026-12-02T21:49:25Z","content":"ok"}` + "\n"
	if err := os.WriteFile(transcript, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// transcript_full.jsonl carries the same turns and must be ignored by the Antigravity source.
	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	batch, err := harvest.ReadNewAntigravityRecords(transcript, 0, nil)
	if err != nil {
		t.Fatalf("ReadNewAntigravityRecords: %v", err)
	}
	if len(batch.Records) != 1 {
		t.Fatalf("len(Records) = %d, want 1", len(batch.Records))
	}
	r := batch.Records[0]
	if r.SessionID != sid {
		t.Errorf("SessionID = %q, want %q", r.SessionID, sid)
	}
	if r.Model != "gemini-4-neon" || r.Effort != "medium" {
		t.Errorf("(Model, Effort) = (%q, %q), want (gemini-4-neon, medium)", r.Model, r.Effort)
	}
	if r.Usage.InputTokens != 1200 || r.Usage.CacheReadInputTokens != 500 || r.Usage.OutputTokens != 80 {
		t.Errorf("Usage = %+v, want input=1200 cache_read=500 output=80", r.Usage)
	}
	if len(batch.Commands) != 1 || batch.Commands[0].Command != "flow stage begin -command /flow -stage flow.plan demo" {
		t.Errorf("Commands = %+v, want unquoted flow stage begin command", batch.Commands)
	}

	// Watcher with NewAntigravitySource must harvest transcript.jsonl and ignore transcript_full.jsonl.
	sink := newFakeHarvestSink()
	w := harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(root)}, sink, harvest.NewAttributor(&fakeWindowSource{}), harvest.NoDeps{}, nil)
	n, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if n != 1 {
		t.Errorf("RunOnce committed %d files, want 1 (transcript_full.jsonl must be ignored)", n)
	}
}
