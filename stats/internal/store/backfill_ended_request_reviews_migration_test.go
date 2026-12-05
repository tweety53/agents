package store_test

import (
	"context"
	"os"
	"testing"
)

// TestMigration0140BackfillsReviewsOfEndedRequests pins 0140: a review-panel
// agent whose only open stage run belongs to an ended request of its own
// change gets the row 0138 would give it -- zero length at that run's start,
// JSON-null time split, completed, on the coordinator's token and session,
// with a -backfilled-<seq> key where its key is taken. An agent also in an
// open run of an open request, one in an open run with no request, one in an
// open run whose request number has ended only on another change, and one a
// row of another change already names get none, and a second run adds nothing.
func TestMigration0140BackfillsReviewsOfEndedRequests(t *testing.T) {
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
	exec(`INSERT INTO changes (id, project_key, name, state, updated_at, updated_by) VALUES
		(900, 'p', 'kan-1', 'IMPLEMENTING', now(), 't'),
		(901, 'p', 'kan-2', 'IMPLEMENTING', now(), 't')`)
	exec(`INSERT INTO requests (change_id, n, title, ended_at, outcome) VALUES
		(900, 21, 'ended', '2026-12-05 15:11Z', 'landed'),
		(900, 30, 'open', NULL, NULL),
		(901, 22, 'ended on kan-2 only', '2026-12-05 15:11Z', 'landed')`)
	exec(`INSERT INTO stage_runs (id, change_id, harness, session_id, session_token, command, stage, attempt, started_at, ended_at, request_n, metrics) VALUES
		(801, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.plan', 1, '2026-12-05 14:57Z', NULL, 21, '{"dispatches": {
			"b01": {"description": "panel-1-primary review verifier removal (r23)", "agent_type": "flow-high", "model": "opus"},
			"b02": {"description": "panel-2-primary re-review fixes", "agent_type": "flow-low", "model": "opus"},
			"b03": {"description": "panel-1-test-sanity check deleted tests", "agent_type": "flow-low", "model": "sonnet"},
			"b04": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"},
			"b06": {"description": "panel-1-failure-modes review", "agent_type": "flow-low", "model": "opus"},
			"b07": {"description": "panel-1-primary review stale cleanup", "agent_type": "flow-medium", "model": "opus"},
			"c02": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"}}}'),
		(802, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.implement', 1, '2026-12-05 19:03Z', NULL, 30, '{"dispatches": {
			"b05": {"description": "panel-1-primary review (r30)", "agent_type": "flow-low", "model": "opus"},
			"b06": {"description": "panel-1-failure-modes review", "agent_type": "flow-low", "model": "opus"}}}'),
		(803, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.plan', 2, '2026-12-05 14:00Z', NULL, NULL, '{"dispatches": {
			"c03": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"}}}'),
		(804, 900, 'claude-code', 's1', 'cc-s1-main', '/flow-interactive', 'flow.plan', 3, '2026-12-05 14:00Z', NULL, 22, '{"dispatches": {
			"c01": {"description": "panel-1-primary review", "agent_type": "flow-low", "model": "opus"}}}')`)
	exec(`INSERT INTO dispatches (change_id, seq, role, model, agent_id, dispatch_key, session_token, started_at, ended_at, outcome, policy_role) VALUES
		(900, 1, 'panel-reviewer', 'opus', 'b04', 'panel-1-primary', 'cc-s1-main', '2026-12-05 15:00Z', '2026-12-05 15:10Z', 'completed', 'panel-reviewer'),
		(901, 1, 'panel-reviewer', 'opus', 'c02', 'panel-1-primary', 'cc-s9-main', '2026-12-05 15:00Z', '2026-12-05 15:10Z', 'completed', 'panel-reviewer')`)
	b, err := os.ReadFile("migrations/0140_backfill_reviews_of_ended_requests.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	exec(string(b))

	rows, err := pool.Query(ctx, `SELECT agent_id, role || ' ' || policy_role || ' ' || slot || ' ' || model || ' ' || effort || ' ' ||
		COALESCE(request::text, '-') || ' ' || dispatch_key || ' ' || session_token || ' ' || session_id || ' ' || stage_run_id || ' ' ||
		to_char(started_at AT TIME ZONE 'UTC', 'HH24:MI') || '-' || to_char(ended_at AT TIME ZONE 'UTC', 'HH24:MI') || ' ' ||
		outcome || ' ' || time_split::text || ' ' || metrics::text
		FROM dispatches WHERE notes LIKE 'backfilled by 0140%' ORDER BY agent_id`)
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
		"b01": "panel-reviewer panel-reviewer primary opus high 23 panel-1-primary cc-s1-main s1 801 14:57-14:57 completed null {}",
		"b02": "panel-rerun panel-rerun primary opus low - panel-2-primary cc-s1-main s1 801 14:57-14:57 completed null {}",
		"b03": "panel-reviewer panel-reviewer test-sanity sonnet low - panel-1-test-sanity cc-s1-main s1 801 14:57-14:57 completed null {}",
		"b07": "panel-reviewer panel-reviewer primary opus medium - panel-1-primary-backfilled-5 cc-s1-main s1 801 14:57-14:57 completed null {}",
	}
	if len(got) != len(want) {
		t.Errorf("backfilled agents %v, want b01..b03, b07", got)
	}
	for a, w := range want {
		if got[a] != w {
			t.Errorf("%s = %q, want %q", a, got[a], w)
		}
	}
}
