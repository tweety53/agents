package store_test

import (
	"context"
	"os"
	"testing"
)

// TestMigration0141BackfillsReviewsFromTranscripts pins 0141: a listed agent
// gets the role, request and model its transcript names, the effort of its
// agent type, zero length at its first stage run's start, on the
// coordinator's token, with a -backfilled-<seq> key where its key is taken.
// A listed agent a row already names, one whose stored description is not
// its listed key, and an unlisted agent get none, and a second run adds nothing.
func TestMigration0141BackfillsReviewsFromTranscripts(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO projects (project_key, main_checkout_path) VALUES ('p', '/tmp/p')`)
	exec(`INSERT INTO changes (id, project_key, name, state, updated_at, updated_by) VALUES (900, 'p', 'kan-1', 'IMPLEMENTING', now(), 't')`)
	exec(`INSERT INTO stage_runs (id, change_id, harness, session_id, session_token, command, stage, attempt, started_at, ended_at, request_n, metrics) VALUES
		(801, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.implement', 1, '2026-11-29 21:06Z', '2026-11-29 21:09Z', 47, '{"dispatches": {
			"a070d2fcb4ad75ae1": {"description": "panel-29-primary", "agent_type": "flow-medium", "model": "opus"},
			"a07b12c9c8dbad15c": {"description": "panel-39-security", "agent_type": "flow-low", "model": "sonnet"},
			"a0d090e34e5dd1c76": {"description": "panel-39-primary", "agent_type": "flow-low", "model": "opus"},
			"a1405cd1f94f8c459": {"description": "panel-9-other", "agent_type": "flow-low", "model": "sonnet"},
			"zzz": {"description": "panel-29-primary", "agent_type": "flow-low", "model": "opus"}}}'),
		(802, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.verify', 1, '2026-11-30 08:33Z', '2026-11-30 08:34Z', 57, '{"dispatches": {
			"a07b12c9c8dbad15c": {"description": "panel-39-security", "agent_type": "flow-low", "model": "sonnet"}}}')`)
	exec(`INSERT INTO dispatches (change_id, seq, role, model, agent_id, dispatch_key, session_token, started_at, ended_at, outcome, policy_role, request) VALUES
		(900, 1, 'panel-rerun', 'opus', 'a0d090e34e5dd1c76', 'panel-39-primary', 'cc-s1-main', '2026-11-30 08:33Z', '2026-11-30 08:40Z', 'completed', 'panel-rerun', 57),
		(900, 2, 'panel-reviewer', 'opus', 'x1', 'panel-29-primary', 'cc-s1-main', '2026-11-29 21:00Z', '2026-11-29 21:05Z', 'completed', 'panel-reviewer', 47)`)
	b, err := os.ReadFile("migrations/0141_backfill_reviews_from_transcripts.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	rows, err := pool.Query(ctx, `SELECT agent_id, role || ' ' || policy_role || ' ' || slot || ' ' || model || ' ' || effort || ' ' ||
		request::text || ' ' || dispatch_key || ' ' || session_token || ' ' || session_id || ' ' || stage_run_id || ' ' ||
		to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI') || '-' || to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI') || ' ' ||
		outcome || ' ' || time_split::text || ' ' || metrics::text
		FROM dispatches WHERE notes LIKE 'backfilled by 0141%' ORDER BY agent_id`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var a, row string
		if err := rows.Scan(&a, &row); err != nil {
			t.Fatal(err)
		}
		got[a] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"a070d2fcb4ad75ae1": "panel-reviewer panel-reviewer primary opus medium 47 panel-29-primary-backfilled-3 cc-s1-main s1 801 21:06-21:06 completed null {}",
		"a07b12c9c8dbad15c": "panel-rerun panel-rerun security sonnet low 57 panel-39-security cc-s1-main s1 801 21:06-21:06 completed null {}",
	}
	if len(got) != len(want) {
		t.Errorf("backfilled agents %v, want a070…, a07b…", got)
	}
	for a, w := range want {
		if got[a] != w {
			t.Errorf("%s = %q, want %q", a, got[a], w)
		}
	}
}
